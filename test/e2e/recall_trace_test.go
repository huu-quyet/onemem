package e2e

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/platform/config"
)

// TestFeedbackRightAfterRecall judges each recall at once, before the background
// writer stored its trace, then reads the verdicts back.
func TestFeedbackRightAfterRecall(t *testing.T) {
	h := newLimitedHarness(t, config.Config{})
	s := newSession(auth.SeedTenantID, auth.SeedUserID, "claude-code")
	_, started := h.postEvents(startEvent(s, "startup"))
	mustAccepted(t, started, 1)
	_, noted := h.postEvents(noteEvent(s, "the staging database is called heron"))
	mustAccepted(t, noted, 1)

	type trace struct {
		TraceID string `json:"trace_id"`
		Items   []struct {
			ID      string   `json:"id"`
			Sources []string `json:"sources"`
		} `json:"items"`
		Feedback []struct {
			ItemID  string `json:"item_id"`
			Verdict string `json:"verdict"`
		} `json:"feedback"`
	}
	const rounds = 20
	var last string
	for range rounds {
		status, body := h.do(http.MethodPost, "/v1/recall", map[string]any{"query": "staging database"})
		var res struct {
			TraceID string `json:"trace_id"`
			Items   []struct {
				ID string `json:"id"`
			} `json:"items"`
		}
		if err := json.Unmarshal(body, &res); err != nil || status != http.StatusOK || res.TraceID == "" || len(res.Items) == 0 {
			t.Fatalf("recall %d: %s", status, body)
		}
		last = res.TraceID
		if status, body := h.do(http.MethodPost, "/v1/feedback", map[string]any{"trace_id": last, "item_ids": []string{res.Items[0].ID}, "verdict": "useful"}); status != http.StatusOK {
			t.Fatalf("feedback %d: %s", status, body)
		}
	}

	status, body := h.do(http.MethodGet, "/v1/recalls?limit=5", nil)
	var page struct {
		Recalls    []trace `json:"recalls"`
		NextBefore string  `json:"next_before"`
	}
	if err := json.Unmarshal(body, &page); err != nil || status != http.StatusOK || len(page.Recalls) != 5 || page.Recalls[0].TraceID != last {
		t.Fatalf("recalls %d: %s", status, body)
	}
	if got := page.Recalls[0]; len(got.Feedback) != 1 || got.Feedback[0].Verdict != "useful" || got.Feedback[0].ItemID != got.Items[0].ID || len(got.Items[0].Sources) == 0 {
		t.Fatalf("trace = %+v", got)
	}
	if strings.Contains(string(body), "heron") || strings.Contains(string(body), "staging") {
		t.Fatalf("a trace carries text: %s", body)
	}
	_, body = h.do(http.MethodGet, "/v1/recalls?limit=200&before="+page.NextBefore, nil)
	page.Recalls = nil
	if err := json.Unmarshal(body, &page); err != nil || len(page.Recalls) != rounds-5 {
		t.Fatalf("second page has %d recalls, want %d: %s", len(page.Recalls), rounds-5, body)
	}
	if status, body := h.do(http.MethodGet, "/v1/recalls/"+last, nil); status != http.StatusOK || !strings.Contains(string(body), last) {
		t.Fatalf("one recall %d: %s", status, body)
	}

	const unknown = "0190a1b2-0000-7000-8000-000000000001"
	for name, tc := range map[string]struct {
		body map[string]any
		want int
	}{
		"unknown trace":   {map[string]any{"trace_id": unknown, "verdict": "useful"}, http.StatusNotFound},
		"not a trace id":  {map[string]any{"trace_id": "x", "verdict": "useful"}, http.StatusBadRequest},
		"unknown verdict": {map[string]any{"trace_id": last, "verdict": "meh"}, http.StatusBadRequest},
		"foreign item":    {map[string]any{"trace_id": last, "item_ids": []string{unknown}, "verdict": "useful"}, http.StatusBadRequest},
	} {
		if status, body := h.do(http.MethodPost, "/v1/feedback", tc.body); status != tc.want {
			t.Errorf("%s: %d, want %d: %s", name, status, tc.want, body)
		}
	}
}

// TestRecallsJoinTheRunsOfTheirTurn reads a run from the timeline of a session and
// finds what it was answered with by the same ids.
func TestRecallsJoinTheRunsOfTheirTurn(t *testing.T) {
	h := newLimitedHarness(t, config.Config{})
	s := newSession(auth.SeedTenantID, auth.SeedUserID, "claude-code")
	_, started := h.postEvents(startEvent(s, "startup"))
	mustAccepted(t, started, 1)
	asked := turnEvent(s, event.RoleUser, "where is staging?")
	asked.TurnID, asked.RunID = "turn-"+s.id, "run-"+s.id
	_, stored := h.postEvents(asked)
	mustAccepted(t, stored, 1)

	ask := func(turn, run string) (string, int, string) {
		status, body := h.do(http.MethodPost, "/v1/recall", map[string]any{"query": "staging", "turn_id": turn, "run_id": run})
		var res struct {
			TraceID string `json:"trace_id"`
		}
		_ = json.Unmarshal(body, &res)
		return res.TraceID, status, string(body)
	}
	want, status, body := ask(asked.TurnID, asked.RunID)
	if status != http.StatusOK || want == "" {
		t.Fatalf("recall %d: %s", status, body)
	}
	if _, status, body := ask("another-turn", asked.RunID); status != http.StatusOK {
		t.Fatalf("recall of another turn %d: %s", status, body)
	}
	if _, status, body := ask("has space", ""); status != http.StatusBadRequest || !strings.Contains(body, "invalid_request") {
		t.Fatalf("malformed turn_id %d: %s", status, body)
	}

	_, raw := h.do(http.MethodGet, "/v1/sessions/"+s.id+"/runs", nil)
	var timeline struct {
		Runs []struct {
			TurnID string `json:"turn_id"`
			RunID  string `json:"run_id"`
		} `json:"runs"`
	}
	if err := json.Unmarshal(raw, &timeline); err != nil || len(timeline.Runs) != 1 {
		t.Fatalf("runs: %s", raw)
	}
	run := timeline.Runs[0]
	path := "/v1/recalls?turn_id=" + run.TurnID + "&run_id=" + run.RunID
	var page struct {
		Recalls []struct {
			TraceID string `json:"trace_id"`
			TurnID  string `json:"turn_id"`
			RunID   string `json:"run_id"`
		} `json:"recalls"`
	}
	// The trace is written behind the recall.
	for deadline := time.Now().Add(10 * time.Second); len(page.Recalls) == 0 && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		status, raw = h.do(http.MethodGet, path, nil)
		if err := json.Unmarshal(raw, &page); err != nil || status != http.StatusOK {
			t.Fatalf("recalls %d: %s", status, raw)
		}
	}
	if len(page.Recalls) != 1 || page.Recalls[0].TraceID != want || page.Recalls[0].TurnID != run.TurnID || page.Recalls[0].RunID != run.RunID {
		t.Fatalf("recalls of the turn = %s, want only %s", raw, want)
	}
}
