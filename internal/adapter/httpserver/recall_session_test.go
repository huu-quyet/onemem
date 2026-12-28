package httpserver

import (
	"net/http"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/usecase/recall"
)

// A client that names its own session writes into the session UUID of that name.
// A recall that sends the same name belongs to the same session.
func TestARecallNamesTheSessionAsAWriteDoes(t *testing.T) {
	f := newRegistryFixture(t)
	f.asOwner(t)
	f.srv.WithRecallTraces(recall.NewTraceLog(f.st, time.Hour, nil))

	status, written := registryDo(t, f.ts, http.MethodPost, "/v1/memories",
		map[string]any{"session_id": "chat-1", "content": "the staging database is called heron"})
	if status >= http.StatusMultipleChoices {
		t.Fatalf("write = %d %v", status, written)
	}
	session, _ := written["session_id"].(string)
	if session == "" || session == "chat-1" {
		t.Fatalf("write names no session UUID: %v", written)
	}

	status, got := registryDo(t, f.ts, http.MethodPost, "/v1/recall", map[string]any{
		"query": "staging database", "scope": map[string]any{"session_id": "chat-1"},
	})
	if status != http.StatusOK {
		t.Fatalf("recall = %d %v", status, got)
	}
	for _, filter := range []string{session, "chat-1"} {
		status, listed := registryDo(t, f.ts, http.MethodGet, "/v1/recalls?session_id="+filter, nil)
		recalls, _ := listed["recalls"].([]any)
		if status != http.StatusOK || len(recalls) != 1 {
			t.Fatalf("recalls of session %q = %d %v", filter, status, listed)
		}
		if id := recalls[0].(map[string]any)["session_id"]; id != session {
			t.Fatalf("the recall is in session %v, the write in %s", id, session)
		}
	}
}
