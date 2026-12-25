package mcp

import (
	"context"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/huu-quyet/onemem/internal/domain/event"
)

func TestRetainRecordsTurnsInOneSession(t *testing.T) {
	be := &stubBackend{}
	session := connect(t, be, nil)

	var out retainOut
	call(t, session, "retain", map[string]any{"messages": []map[string]any{
		{"role": "user", "content": "we ship on Fridays"},
		{"role": "assistant", "content": "noted"},
	}}, &out)
	if out.SessionID == "" || out.Accepted != 2 {
		t.Fatalf("unexpected retain output: %+v", out)
	}
	call(t, session, "retain", map[string]any{"content": "and freeze on holidays"}, &out)

	got := be.recorded()
	if len(got) != 4 {
		t.Fatalf("want session_start plus three turns, got %d events", len(got))
	}
	if got[0].Kind != event.KindSessionStart {
		t.Fatalf("first event is not a session start: %+v", got[0])
	}
	for i, wantRole := range []event.Role{event.RoleUser, event.RoleAssistant, event.RoleUser} {
		ev := got[i+1]
		if ev.Kind != event.KindTurn || ev.Role != wantRole || ev.SessionID != got[0].SessionID {
			t.Fatalf("event %d = %+v, want a %s turn in the session", i+1, ev, wantRole)
		}
	}
}

func TestRetainRejectsBadMessages(t *testing.T) {
	be := &stubBackend{}
	session := connect(t, be, nil)
	for name, args := range map[string]map[string]any{
		"empty":    {},
		"bad role": {"messages": []map[string]any{{"role": "robot", "content": "x"}}},
		"both":     {"content": "a", "messages": []map[string]any{{"role": "user", "content": "b"}}},
	} {
		res, err := session.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: "retain", Arguments: args})
		if err != nil {
			t.Fatalf("%s: call: %v", name, err)
		}
		if !res.IsError {
			t.Fatalf("%s: accepted", name)
		}
	}
	if n := len(be.recorded()); n != 0 {
		t.Fatalf("rejected calls wrote %d events", n)
	}
}
