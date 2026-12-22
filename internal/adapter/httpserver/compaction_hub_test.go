package httpserver

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/cache"
	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/usecase/memory"
)

// A tenant that selects hub compaction without a configured summary model must
// still get a summary, and the response must say it came from the fallback.
// This path stays synchronous: there is no model call to move off the request.
func TestHubCompactionWithoutModelDegrades(t *testing.T) {
	src := &switchableSource{}
	src.set(t, func(p *policy.Policy) { p.Compaction.Mode = "hub" })
	ts, _ := newTestServerAt(t, cache.NewNop(), 0, func(s *Server) { s.WithTenantPolicies(src, 0) })
	postEventsJSON(t, ts, eventsBody(t, claudeFixtures(t)))

	resp, out := postJSON(t, ts, "/v1/compact", map[string]any{
		"session_id": claudeSession, "target_tokens": 2000,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("hub compact without a model: %d %v", resp.StatusCode, out)
	}
	if out["summary"] == "" {
		t.Fatal("hub compaction without a model produced no summary")
	}
	degraded, _ := out["degraded"].([]any)
	found := false
	for _, d := range degraded {
		if d == "no_summary_model" {
			found = true
		}
	}
	if !found {
		t.Fatalf("degraded = %v, want no_summary_model", degraded)
	}
}

// fakeChatter returns a fixed summary so hub compaction has a model to call.
type fakeChatter struct{ text string }

func (f fakeChatter) Model() string { return "fake-summary" }
func (f fakeChatter) Chat(context.Context, llm.ChatRequest) (llm.ChatResponse, error) {
	return llm.ChatResponse{Text: f.text}, nil
}

// Hub compaction with a configured model must not hold the request open: it is
// accepted with 202 and finished on the background queue, then readable by job
// id.
func TestHubCompactionWithModelIsAsync(t *testing.T) {
	src := &switchableSource{}
	src.set(t, func(p *policy.Policy) { p.Compaction.Mode = "hub" })
	ts, _ := newTestServerAt(t, cache.NewNop(), 0, func(s *Server) {
		s.WithTenantPolicies(src, 0)
		s.WithSummarizer(&memory.LLM{
			Chatter:       fakeChatter{text: "- summary from the model"},
			PromptVersion: memory.SummaryPromptVersion,
		})
	})
	postEventsJSON(t, ts, eventsBody(t, claudeFixtures(t)))

	resp, out := postJSON(t, ts, "/v1/compact", map[string]any{
		"session_id": claudeSession, "target_tokens": 2000,
	})
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("hub compact with a model: %d %v, want 202", resp.StatusCode, out)
	}
	jobID, _ := out["job_id"].(string)
	if jobID == "" {
		t.Fatalf("202 response has no job_id: %v", out)
	}

	// Poll until the job settles. The fake chatter returns immediately, so a
	// short deadline is enough.
	var job map[string]any
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		jr, jout := getJSON(t, ts, "/v1/compact/jobs/"+jobID)
		if jr.StatusCode != http.StatusOK {
			t.Fatalf("job poll: %d %v", jr.StatusCode, jout)
		}
		job = jout
		if job["status"] != "running" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if job["status"] != "done" {
		t.Fatalf("job status = %v, want done (%v)", job["status"], job)
	}
	if job["model"] != "fake-summary" {
		t.Fatalf("job model = %v, want fake-summary", job["model"])
	}
	if job["prompt_version"] != memory.SummaryPromptVersion {
		t.Fatalf("job prompt_version = %v, want %s", job["prompt_version"], memory.SummaryPromptVersion)
	}
	if gen, _ := job["generation"].(float64); gen < 1 {
		t.Fatalf("job generation = %v, want >= 1", job["generation"])
	}
}

// An unknown job id is a 404, not an empty 200.
func TestCompactionJobNotFound(t *testing.T) {
	ts, _ := newTestServerWithCache(t, cache.NewNop())
	resp, _ := getJSON(t, ts, "/v1/compact/jobs/cmp_does_not_exist")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown job: %d, want 404", resp.StatusCode)
	}
}
