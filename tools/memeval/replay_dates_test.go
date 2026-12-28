package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/tools/memeval/loaders"
)

// promptKeeper keeps what the models are asked and answers nothing of use.
type promptKeeper struct {
	mu      sync.Mutex
	reply   string
	prompts []string
}

func (p *promptKeeper) Model() string { return "keeper" }
func (p *promptKeeper) Chat(_ context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prompts = append(p.prompts, req.Messages[len(req.Messages)-1].Content)
	return llm.ChatResponse{Text: p.reply}, nil
}

// A cassette is keyed on the prompt. The extraction prompt carries the day of
// every turn and the judge reads the dates of the rendered context, so neither
// may be the day of the run.
func TestModelsReadTheDatasetDaysNotTheDayOfTheRun(t *testing.T) {
	dsn := os.Getenv("ONEMEM_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("ONEMEM_TEST_PG_DSN is not set")
	}
	logs := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { slog.SetDefault(logs) })
	session := func(id, date string) loaders.Session {
		return loaders.Session{ID: id, Date: date, Turns: []loaders.Turn{{Role: "user", Content: "The demo of " + id + " was yesterday."}}}
	}
	for name, tc := range map[string]struct {
		sessions []loaders.Session
		want     []string
	}{
		"dated":   {[]loaders.Session{session("s1", "2023-05-20T10:00:00Z")}, []string{"2023-05-20 Saturday"}},
		"undated": {[]loaders.Session{session("s1", ""), session("s2", "")}, []string{"2024-01-01 Monday", "2024-01-02 Tuesday"}},
	} {
		t.Run(name, func(t *testing.T) {
			opt, err := oneMemOptions(dsn, t.TempDir(), evalTopK, evalModels{}, false, true, 0.5)
			if err != nil {
				t.Fatal(err)
			}
			model := &promptKeeper{reply: `{"candidates":[{"kind":"fact","statement":"The demo was held.","confidence":0.9,"source_turns":[0],"evidence":"The demo of"}]}`}
			opt.Models.Chatter = model
			ds := &Dataset{Instances: []loaders.Instance{{ID: "q-" + name, Question: "When was the demo?", Answer: "yesterday", Sessions: tc.sessions}}}
			if _, err := (&runner{ds: ds, opt: opt, judge: ChatterJudge{chatter: model}}).runOnce(context.Background(), 1); err != nil {
				t.Fatal(err)
			}
			var days []string
			rendered := false
			for _, p := range model.prompts {
				rendered = rendered || strings.Contains(p, "The demo was held.") && strings.Contains(p, "<memory ")
				if strings.Contains(p, time.Now().UTC().Format("2006-")) {
					t.Errorf("a prompt carries the year of the run: %s", p)
				}
				for _, m := range regexp.MustCompile(`"date":"([^"]+)"`).FindAllStringSubmatch(p, -1) {
					days = append(days, m[1])
				}
			}
			if !slices.Equal(days, tc.want) {
				t.Errorf("days = %q, want %q", days, tc.want)
			}
			if !rendered {
				t.Errorf("the judge read no rendered memory: %q", model.prompts)
			}
		})
	}
}

// The distilled notes of the built-in sets repeat a turn word for word, and the
// system under test does not ingest notes while it extracts.
func TestControlsDoNotReadATurnTwice(t *testing.T) {
	ds := &Dataset{Instances: []loaders.Instance{{ID: "q", Question: "Which port?", Sessions: []loaders.Session{{
		ID: "s", Date: "2024-01-01T09:00:00Z",
		Turns: []loaders.Turn{{Role: "user", Speaker: "Lan", Content: "The gateway listens on port 8080."}},
		Notes: []string{"The gateway listens on  port 8080.", "Lan owns the gateway."},
	}}}}}
	for _, system := range []string{"full", "vector"} {
		model := &promptKeeper{}
		q := &qaRun{
			ds: ds, models: evalModels{Chatter: model, Embedder: &fixedEmbedder{}}, topK: 10, budget: 4000,
			fullLimit: 4000, parallel: 1, slots: make(chan struct{}, 1), stdout: io.Discard,
		}
		if _, err := q.system(context.Background(), system); err != nil {
			t.Fatal(err)
		}
		if len(model.prompts) == 0 {
			t.Fatalf("%s: no model call", system)
		}
		asked := model.prompts[0]
		if strings.Count(asked, "port 8080") != 1 || !strings.Contains(asked, "Lan owns the gateway.") {
			t.Errorf("%s: %s", system, asked)
		}
	}
	if len(ds.Instances[0].Sessions[0].Notes) != 2 {
		t.Error("the dataset lost a note, which onemem still needs")
	}
}
