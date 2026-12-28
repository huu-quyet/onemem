package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/tools/memeval/loaders"
)

// scriptedChat answers from the memory text it is shown and grades by equality,
// so a run's numbers depend only on what each system handed over.
type scriptedChat struct{ err error }

func (scriptedChat) Model() string { return "scripted" }
func (s scriptedChat) Chat(_ context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	if s.err != nil {
		return llm.ChatResponse{}, s.err
	}
	user := req.Messages[1].Content
	line := func(prefix string) string {
		for _, l := range strings.Split(user, "\n") {
			if rest, ok := strings.CutPrefix(l, prefix); ok {
				return rest
			}
		}
		return ""
	}
	reply := "0"
	switch req.Messages[0].Content {
	case answerPrompt:
		reply = declined
		if strings.Contains(user, "port is 8080") {
			reply = "8080"
		}
	case judgeQAPrompt:
		if line("Gold answer: ") == line("Answer: ") {
			reply = "1"
		}
	case judgeClaimPrompt:
		if line("Reply to classify: ") != declined {
			reply = "1"
		}
	}
	return llm.ChatResponse{Text: reply, InputTokens: 10, OutputTokens: 1}, nil
}

type wordEmbedder struct{}

func (wordEmbedder) Model() string { return "words" }
func (wordEmbedder) Dim() int      { return 2 }
func (wordEmbedder) Embed(_ context.Context, _ llm.Kind, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		out[i] = []float32{0.1, 1}
		if strings.Contains(t, "port") {
			out[i] = []float32{1, 0.1}
		}
	}
	return out, nil
}

func portDataset() *Dataset {
	filler := loaders.Turn{Role: "user", Content: "we talked about lunch"}
	return &Dataset{
		Haystacks: map[string][]loaders.Session{"h": {
			{ID: "s1", Date: "2024-03-01T00:00:00Z", Turns: []loaders.Turn{{Role: "user", Speaker: "An", Content: "the port is 8080"}}},
			{ID: "s2", Date: "2024-03-02T00:00:00Z", Turns: []loaders.Turn{filler, filler, filler}},
		}},
		Instances: []loaders.Instance{
			{ID: "q1", Dataset: "d", Haystack: "h", Question: "which port?", Answer: "8080"},
			{ID: "q2", Dataset: "d", Haystack: "h", Question: "which color?", Abstain: true},
		},
	}
}

func testRun(chat llm.Chatter) *qaRun {
	return &qaRun{
		ds: portDataset(), models: evalModels{Chatter: chat, Embedder: wordEmbedder{}},
		topK: 1, budget: 100, fullLimit: 1000, parallel: 2, slots: make(chan struct{}, 2), stdout: &strings.Builder{},
	}
}

func TestControlsAnswerOnlyWhatTheyHandOver(t *testing.T) {
	for name, right := range map[string]float64{"none": 0, "vector": 1, "full": 1} {
		got, err := testRun(scriptedChat{}).system(context.Background(), name)
		if err != nil {
			t.Fatal(err)
		}
		if got.Failed != 0 || got.Rows[0].Score != right {
			t.Errorf("%s: q1 = %v, failed %d", name, got.Rows[0].Score, got.Failed)
		}
	}
}

func TestATurnCarriesItsDateAndSpeaker(t *testing.T) {
	got := readableSessions(portDataset().Haystacks["h"], true)[0].Turns[0].Content
	if got != "[2024-03-01] An: the port is 8080" {
		t.Fatalf("turn = %q", got)
	}
}

func TestFullContextKeepsTheNewestHistory(t *testing.T) {
	f := &fullContext{limit: 12}
	if err := f.Ingest(context.Background(), runGroup{sessions: portDataset().Haystacks["h"]}); err != nil {
		t.Fatal(err)
	}
	if !f.out.Truncated || strings.Contains(f.out.Text, "8080") || !strings.Contains(f.out.Text, "lunch") {
		t.Fatalf("got %+v", f.out)
	}
}

func TestAFailedModelIsNotAWrongAnswer(t *testing.T) {
	run := testRun(scriptedChat{err: errCassetteMiss})
	got, err := run.system(context.Background(), "full")
	if err != nil {
		t.Fatal(err)
	}
	if got.Failed != 2 || got.Score.N != 0 || !strings.HasPrefix(got.Rows[0].Error, "answer: ") {
		t.Fatalf("got %+v", got)
	}
}

func TestTheTokenCapStopsASystem(t *testing.T) {
	meter := &meteredChatter{inner: scriptedChat{}, slots: make(chan struct{}, 1), cap: 11}
	req := llm.ChatRequest{Messages: []llm.Message{{Content: "x"}, {Content: "y"}}}
	if _, err := meter.Chat(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if _, err := meter.Chat(context.Background(), req); !errors.Is(err, errTokenCap) {
		t.Fatalf("err = %v", err)
	}
}

func TestSamplingIsStableAndCoversEveryCategory(t *testing.T) {
	var all []loaders.Instance
	for i := range 100 {
		category := "common"
		if i%10 == 0 {
			category = "rare"
		}
		all = append(all, loaders.Instance{ID: fmt.Sprint("q", i), Dataset: "d", Category: category})
	}
	got := sampleInstances(all, 20)
	rare := 0
	for i, inst := range got {
		if inst.Category == "rare" {
			rare++
		}
		if again := sampleInstances(all, 20)[i]; again.ID != inst.ID {
			t.Fatal("two draws differ")
		}
	}
	if len(got) != 20 || rare != 2 {
		t.Fatalf("drew %d, %d rare", len(got), rare)
	}
}

func TestCalibrationRejectsAJudgeThatAcceptsEverything(t *testing.T) {
	ds := portDataset()
	ds.Instances = append(ds.Instances, loaders.Instance{ID: "q3", Dataset: "d", Haystack: "h", Question: "which city?", Answer: "Hanoi"})
	good, err := calibrateQA(context.Background(), scriptedChat{}, ds, 10)
	if err != nil || !good.passes() {
		t.Fatalf("exact judge: %v, %v", good, err)
	}
	bad, err := calibrateQA(context.Background(), fakeYes{}, ds, 10)
	if err != nil || bad.passes() {
		t.Fatalf("yes-judge passed: %v, %v", bad, err)
	}
}

type fakeYes struct{}

func (fakeYes) Model() string { return "yes" }
func (fakeYes) Chat(context.Context, llm.ChatRequest) (llm.ChatResponse, error) {
	return llm.ChatResponse{Text: "1"}, nil
}

func TestAnInterruptedCassetteResumes(t *testing.T) {
	path := t.TempDir() + "/c.jsonl"
	calls := 0
	ask := func(mode, text string) error {
		cas, err := openCassette(path, mode)
		if err != nil {
			return err
		}
		models, err := recordModels(cas, evalModels{Chatter: tallyChat{&calls}})
		if err != nil {
			return err
		}
		if _, err := models.Chatter.Chat(context.Background(), llm.ChatRequest{Messages: []llm.Message{{Content: text}}}); err != nil {
			return err
		}
		return cas.Close()
	}
	for _, step := range []struct {
		mode, text string
		calls      int
	}{{cassetteRecord, "a", 1}, {cassetteResume, "a", 1}, {cassetteResume, "b", 2}, {cassetteResume, "b", 2}} {
		if err := ask(step.mode, step.text); err != nil || calls != step.calls {
			t.Fatalf("%s %s: calls %d, err %v", step.mode, step.text, calls, err)
		}
	}
	if raw, _ := os.ReadFile(path); strings.Count(string(raw), "\n") != 3 {
		t.Fatalf("cassette:\n%s", raw)
	}
}

type tallyChat struct{ calls *int }

func (tallyChat) Model() string { return "counting" }
func (c tallyChat) Chat(context.Context, llm.ChatRequest) (llm.ChatResponse, error) {
	*c.calls++
	return llm.ChatResponse{Text: "1"}, nil
}
