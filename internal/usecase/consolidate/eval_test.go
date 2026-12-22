package consolidate

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
	"github.com/huu-quyet/onemem/internal/usecase/extract"
)

// evalSample mirrors the judge-free fields of test/eval/data/*.jsonl.
type evalSample struct {
	ID       string `json:"id"`
	Dataset  string `json:"dataset"`
	Question string `json:"question"`
	Answer   string `json:"answer"`
	Abstain  bool   `json:"abstain"`
	Sessions []struct {
		ID    string `json:"id"`
		Turns []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"turns"`
		Notes []string `json:"notes"`
	} `json:"sessions"`
}

// TestExtractionDiagnostics measures what can be measured without a judge
// model: after extraction and consolidation, does the top of recall contain the
// gold answer (knowledge-update), and does recall stay empty when the dataset
// says the answer is absent (abstention)?
//
// It is opt-in because it reads the shared eval corpus and because a quality
// floor is not a correctness invariant of this package.
func TestExtractionDiagnostics(t *testing.T) {
	if os.Getenv("ONEMEM_EVAL") == "" {
		t.Skip("set ONEMEM_EVAL=1 to run the judge-free extraction diagnostics")
	}
	const limit = 25
	root := filepath.Join("..", "..", "..", "test", "eval", "data")

	for _, name := range []string{"knowledge-update.jsonl", "abstention.jsonl"} {
		samples := loadSamples(t, filepath.Join(root, name), limit)
		if len(samples) == 0 {
			t.Fatalf("%s: no samples", name)
		}
		// Both query shapes matter: all-terms favours precision, any-term
		// favours recall. Recording both shows the trade the judge would resolve.
		for _, anyTerm := range []bool{false, true} {
			passed, anywhere, hits := 0, 0, 0
			for _, s := range samples {
				top3, any, n := measureSample(t, s, anyTerm)
				if top3 {
					passed++
				}
				if any {
					anywhere++
				}
				hits += n
			}
			rate := float64(passed) / float64(len(samples)) * 100
			t.Logf("%s (any=%v): %d/%d judge-free passes (%.1f%%), answer anywhere in top-5 %d/%d, mean hits %.1f, extraction on, model none",
				name, anyTerm, passed, len(samples), rate, anywhere, len(samples), float64(hits)/float64(len(samples)))
		}
	}
}

func loadSamples(t *testing.T, path string, limit int) []evalSample {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	var out []evalSample
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var s evalSample
		if err := json.Unmarshal([]byte(line), &s); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		out = append(out, s)
		if len(out) >= limit {
			break
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan %s: %v", path, err)
	}
	return out
}

// measureSample ingests one instance into a fresh database, runs the worker
// once per session, and reports whether recall behaved as the dataset expects.
func measureSample(t *testing.T, s evalSample, anyTerm bool) (top3, anywhere bool, count int) {
	t.Helper()
	ctx := context.Background()
	path := testpg.DSN(t)
	st, err := postgres.Open(ctx, path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()

	scope := domain.Scope{TenantID: auth.SeedTenantID, UserID: auth.SeedUserID, AgentID: "claude-code"}
	ts := time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC)
	w := New(st, extract.New(extract.Config{}), Config{
		Owner: "eval", Batch: 8,
		Rules: Rules{AutoAccept: true, MinConfidence: 0.5},
	})
	for _, session := range s.Sessions {
		var events []event.Event
		add := func(kind event.Kind, role event.Role, content string) {
			ts = ts.Add(time.Second)
			c := content
			events = append(events, event.Event{
				SchemaVersion: 1,
				EventID:       event.NewUUIDv7(),
				TenantID:      auth.SeedTenantID,
				UserID:        auth.SeedUserID,
				SessionID:     uuid.NewSHA1(uuid.NameSpaceOID, []byte(s.ID+"\x00"+session.ID)).String(),
				BranchID:      event.ZeroBranchID,
				Ts:            ts.Format(time.RFC3339Nano),
				AgentID:       "claude-code",
				Provenance:    event.Provenance{Adapter: "eval/harness", AdapterVersion: "0.1.0"},
				Kind:          kind,
				Role:          role,
				Content:       &c,
			})
		}
		// session_start opens the session row the rest of the batch joins.
		add(event.KindSessionStart, "", "")
		events[len(events)-1].Session = &event.Session{Source: event.SourceStartup}
		events[len(events)-1].Content = nil
		for _, turn := range session.Turns {
			add(event.KindTurn, event.Role(turn.Role), turn.Content)
		}
		for _, note := range session.Notes {
			if strings.TrimSpace(note) == "" {
				continue
			}
			add(event.KindNote, "", note)
			events[len(events)-1].Note = &event.Note{Tags: []string{"eval"}}
		}
		if _, err := st.AppendEvents(ctx, scope, events, true); err != nil {
			t.Fatalf("%s: append: %v", s.ID, err)
		}
		sessionID := events[0].SessionID
		if _, err := st.EnqueueJob(ctx, scope, domain.JobInput{
			Kind: "extract", Trigger: "session_end", SessionID: sessionID,
		}); err != nil {
			t.Fatalf("%s: enqueue: %v", s.ID, err)
		}
	}
	if _, err := w.Step(ctx); err != nil {
		t.Fatalf("%s: step: %v", s.ID, err)
	}

	hits, err := st.RecallFacts(ctx, scope, domain.Query{Text: s.Question, Limit: 5, Any: anyTerm})
	if err != nil {
		t.Fatalf("%s: recall: %v", s.ID, err)
	}
	if s.Abstain {
		return len(hits) == 0, len(hits) == 0, len(hits)
	}
	gold := strings.ToLower(strings.TrimSpace(s.Answer))
	if gold == "" {
		return false, false, len(hits)
	}
	for _, h := range hits {
		if strings.Contains(strings.ToLower(h.Statement), gold) {
			anywhere = true
			break
		}
	}
	top := hits
	if len(top) > 3 {
		top = top[:3]
	}
	for _, h := range top {
		if strings.Contains(strings.ToLower(h.Statement), gold) {
			return true, anywhere, len(hits)
		}
	}
	return false, anywhere, len(hits)
}
