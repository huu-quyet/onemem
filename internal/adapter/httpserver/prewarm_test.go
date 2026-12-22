package httpserver

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/cache"
	"github.com/huu-quyet/onemem/internal/domain/event"
)

// A resumed session warms C3 for the user's recent questions, so its first
// recall of a question the user already asked is served from the hot cache.
func TestSessionStartPrewarmsHotCache(t *testing.T) {
	ts, _ := newTestServerWithCache(t, cache.NewLRU(256))
	const question = "Which database backs the recall index?"

	prev := uuid.Must(uuid.NewV7()).String()
	appendSession(t, ts, prev, "startup", []string{question, "It is PostgreSQL"})

	next := uuid.Must(uuid.NewV7()).String()
	appendSession(t, ts, next, "resume", nil)

	// The warm-up runs off the request path, so wait for it before the first
	// recall: a miss would mean the resume did not warm anything.
	time.Sleep(700 * time.Millisecond)
	_, out := postJSON(t, ts, "/v1/recall", map[string]any{
		"query": question,
		"scope": map[string]any{"session_id": next, "agent_id": "claude-code"},
	})
	if c3 := out["cache"].(map[string]any)["c3"]; c3 != "hit" {
		t.Fatalf("c3 = %v, want the prewarmed entry", c3)
	}
}

// appendSession writes a session_start plus optional user/assistant turns.
func appendSession(t *testing.T, ts *httptest.Server, sessionID, source string, turns []string) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	host := "host-" + sessionID
	prov := event.Provenance{Adapter: "claude-code/hook", AdapterVersion: "1.0.0", HostSessionID: host}
	evs := []event.Event{{
		SchemaVersion: 1, EventID: uuid.Must(uuid.NewV7()).String(),
		TenantID: auth.SeedTenantID, UserID: auth.SeedUserID, AgentID: "claude-code",
		SessionID: sessionID, BranchID: uuid.Nil.String(), Seq: seqPtr(1),
		Ts: now, Kind: event.KindSessionStart,
		Session:    &event.Session{Source: event.SessionSource(source)},
		Provenance: prov,
	}}
	for i, text := range turns {
		role := event.RoleUser
		if i%2 == 1 {
			role = event.RoleAssistant
		}
		evs = append(evs, event.Event{
			SchemaVersion: 1, EventID: uuid.Must(uuid.NewV7()).String(),
			TenantID: auth.SeedTenantID, UserID: auth.SeedUserID, AgentID: "claude-code",
			SessionID: sessionID, BranchID: uuid.Nil.String(), Seq: seqPtr(int64(i + 2)),
			Ts: now, Kind: event.KindTurn, Role: role, Content: &text, Provenance: prov,
		})
	}
	payload, err := json.Marshal(map[string]any{"events": evs})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(ts.URL+"/v1/events", "application/json", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("append session %s: %d", sessionID, resp.StatusCode)
	}
}
