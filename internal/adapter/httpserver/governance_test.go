package httpserver

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/huu-quyet/onemem/internal/adapter/cache"
)

func TestForgetAndCompact(t *testing.T) {
	ts, _ := newTestServerWithCache(t, cache.NewNop())

	evs := claudeFixtures(t)
	raw := make([]json.RawMessage, len(evs))
	for i := range evs {
		raw[i] = evs[i].raw
	}
	body := map[string]any{"events": raw}
	resp, out := postEventsJSON(t, ts, body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("seed events: %d %v", resp.StatusCode, out)
	}

	// dry_run counts but changes nothing.
	resp, out = postJSON(t, ts, "/v1/forget", map[string]any{
		"selector": map[string]any{"session_id": claudeSession}, "dry_run": true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dry-run forget: %d %v", resp.StatusCode, out)
	}
	if got := int(out["tombstones"].(float64)); got != 9 {
		t.Fatalf("dry-run tombstones = %d, want 9", got)
	}
	resp, out = postJSON(t, ts, "/v1/recall", map[string]any{"query": "PostgreSQL", "include_context": true})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("recall after dry-run: %d %v", resp.StatusCode, out)
	}
	if n := len(factItems(out)); n != 1 {
		t.Fatalf("dry-run removed facts: %d items", n)
	}

	// Real forget tombstones and closes the note fact.
	resp, out = postJSON(t, ts, "/v1/forget", map[string]any{
		"selector": map[string]any{"session_id": claudeSession},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("forget: %d %v", resp.StatusCode, out)
	}
	if got := int(out["tombstones"].(float64)); got != 9 {
		t.Fatalf("tombstones = %d, want 9", got)
	}
	if got := int(out["facts_closed"].(float64)); got != 1 {
		t.Fatalf("facts_closed = %d, want 1", got)
	}
	resp, out = postJSON(t, ts, "/v1/recall", map[string]any{"query": "PostgreSQL"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("recall after forget: %d %v", resp.StatusCode, out)
	}
	if n := len(out["items"].([]any)); n != 0 {
		t.Fatalf("forget left %d facts", n)
	}
	// Second forget is a no-op and must not bump epoch again.
	resp, out = postJSON(t, ts, "/v1/forget", map[string]any{
		"selector": map[string]any{"session_id": claudeSession},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("second forget: %d %v", resp.StatusCode, out)
	}
	if int(out["tombstones"].(float64)) != 0 || int(out["facts_closed"].(float64)) != 0 {
		t.Fatalf("second forget changed rows: %v", out)
	}

	// Compact writes generations without deleting source events.
	resp, out = postJSON(t, ts, "/v1/compact", map[string]any{
		"session_id": claudeSession, "target_tokens": 2000,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("compact: %d %v", resp.StatusCode, out)
	}
	if got := int(out["generation"].(float64)); got != 1 {
		t.Fatalf("generation = %d, want 1", got)
	}
	if out["summary"] == "" {
		t.Fatal("empty summary")
	}
	resp, out = postJSON(t, ts, "/v1/compact", map[string]any{
		"session_id": claudeSession, "target_tokens": 2000,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("second compact: %d %v", resp.StatusCode, out)
	}
	if got := int(out["generation"].(float64)); got != 2 {
		t.Fatalf("generation = %d, want 2", got)
	}
}
