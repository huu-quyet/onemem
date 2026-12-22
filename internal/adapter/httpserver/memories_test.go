package httpserver

import (
	"net/http"
	"strings"
	"testing"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/domain/event"
)

// TestMemoriesRetainsPlainMessages covers the plug-in surface: any agent id,
// a caller-chosen session name, one session start per session, idempotent
// retries by message id, and recall of what was retained.
func TestMemoriesRetainsPlainMessages(t *testing.T) {
	f := newRegistryFixture(t)
	f.asOwner(t)

	status, out := registryDo(t, f.ts, http.MethodPost, "/v1/memories", map[string]any{
		"agent_id":   "my-custom-agent",
		"session_id": "chat-1",
		"content":    "We deploy the billing service on Fridays at 4pm",
	})
	if status != http.StatusOK {
		t.Fatalf("first retain: %d %v", status, out)
	}
	wantSession := event.DeterministicID("session", auth.SeedTenantID, auth.SeedUserID, "my-custom-agent", "chat-1")
	if out["session_id"] != wantSession || out["agent_id"] != "my-custom-agent" {
		t.Fatalf("session = %v agent = %v, want %s my-custom-agent", out["session_id"], out["agent_id"], wantSession)
	}
	if n := len(out["accepted"].([]any)); n != 2 {
		t.Fatalf("first retain accepted %d events, want session_start + turn", n)
	}

	body := map[string]any{
		"agent_id":   "my-custom-agent",
		"session_id": "chat-1",
		"messages": []map[string]any{
			{"id": "m-1", "role": "user", "content": "Which day do we deploy billing?"},
			{"id": "m-2", "role": "assistant", "content": "Fridays at 4pm."},
		},
		"metadata": map[string]any{"framework": "custom-loop"},
	}
	status, out = registryDo(t, f.ts, http.MethodPost, "/v1/memories", body)
	if status != http.StatusOK {
		t.Fatalf("second retain: %d %v", status, out)
	}
	if a, d := len(out["accepted"].([]any)), len(out["duplicates"].([]any)); a != 2 || d != 1 {
		t.Fatalf("second retain accepted=%d duplicates=%d, want 2 turns and the session start as a duplicate", a, d)
	}

	// A retry with the same message ids records nothing new.
	status, out = registryDo(t, f.ts, http.MethodPost, "/v1/memories", body)
	if status != http.StatusOK {
		t.Fatalf("retry: %d %v", status, out)
	}
	if a, d := len(out["accepted"].([]any)), len(out["duplicates"].([]any)); a != 0 || d != 3 {
		t.Fatalf("retry accepted=%d duplicates=%d, want 0 and 3", a, d)
	}

	status, out = registryDo(t, f.ts, http.MethodPost, "/v1/recall", map[string]any{
		"query": "billing deploy Fridays",
		"scope": map[string]any{"session_id": wantSession},
	})
	if status != http.StatusOK {
		t.Fatalf("recall: %d %v", status, out)
	}
	items, _ := out["items"].([]any)
	found := false
	for _, it := range items {
		m, _ := it.(map[string]any)
		if c, _ := m["content"].(string); strings.Contains(c, "Fridays") {
			found = true
		}
	}
	if !found {
		t.Fatalf("recall did not return the retained turn: %v", out)
	}
}

func TestMemoriesSessionsAreTenantScoped(t *testing.T) {
	f := newRegistryFixture(t)
	f.asOwner(t)
	_, a := registryDo(t, f.ts, http.MethodPost, "/v1/memories", map[string]any{"session_id": "shared-name", "content": "hello"})
	f.asTenant(t, f.tenantB, f.userB)
	status, b := registryDo(t, f.ts, http.MethodPost, "/v1/memories", map[string]any{"session_id": "shared-name", "content": "hello"})
	if status != http.StatusOK {
		t.Fatalf("tenant B retain: %d %v", status, b)
	}
	if a["session_id"] == b["session_id"] {
		t.Fatalf("two tenants share session %v", a["session_id"])
	}
}

func TestMemoriesRejectsBadInput(t *testing.T) {
	f := newRegistryFixture(t)
	f.asOwner(t)
	cases := []struct {
		name string
		body map[string]any
		want int
		code string
	}{
		{"empty", map[string]any{}, http.StatusBadRequest, "invalid_request"},
		{"content and messages", map[string]any{"content": "a", "messages": []map[string]any{{"role": "user", "content": "b"}}}, http.StatusBadRequest, "invalid_request"},
		{"unknown field", map[string]any{"content": "a", "kind": "note"}, http.StatusBadRequest, "invalid_request"},
		{"bad role", map[string]any{"messages": []map[string]any{{"role": "robot", "content": "b"}}}, http.StatusUnprocessableEntity, ""},
		{"malformed agent", map[string]any{"agent_id": "My_Agent", "content": "a"}, http.StatusUnprocessableEntity, ""},
		{"secret", map[string]any{"content": "key sk-abcdefghijklmnopqrstuvwxyz012345"}, http.StatusUnprocessableEntity, "unprocessable_event"},
		{"old timestamp", map[string]any{"messages": []map[string]any{{"role": "user", "content": "b", "timestamp": "2001-01-01T00:00:00Z"}}}, http.StatusUnprocessableEntity, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, out := registryDo(t, f.ts, http.MethodPost, "/v1/memories", tc.body)
			if status != tc.want {
				t.Fatalf("status = %d, want %d: %v", status, tc.want, out)
			}
			if tc.code != "" {
				e, _ := out["error"].(map[string]any)
				if e["code"] != tc.code {
					t.Fatalf("code = %v, want %s", e["code"], tc.code)
				}
			}
		})
	}
}

func TestMemoriesNeedsWriteScope(t *testing.T) {
	f := newRegistryFixture(t)
	f.auth.principal = auth.Principal{TenantID: auth.SeedTenantID, UserID: auth.SeedUserID, Scopes: []string{"memory.read"}}
	status, out := registryDo(t, f.ts, http.MethodPost, "/v1/memories", map[string]any{"content": "a"})
	if status != http.StatusForbidden {
		t.Fatalf("read-only retain: %d %v", status, out)
	}
}

// Two people talking to one agent through a session of the same name, such as
// the default one, must not share it.
func TestMemoriesSessionNameIsPerUser(t *testing.T) {
	f := newRegistryFixture(t)
	const colleague = "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9cef"
	if _, err := f.db.Exec(`INSERT INTO users (id, tenant_id, external_ref) VALUES ($1, $2, 'colleague')`, colleague, auth.SeedTenantID); err != nil {
		t.Fatal(err)
	}
	retain := func(user string) string {
		t.Helper()
		f.asTenant(t, auth.SeedTenantID, user)
		status, out := registryDo(t, f.ts, http.MethodPost, "/v1/memories", map[string]any{"content": "hello"})
		if status != http.StatusOK {
			t.Fatalf("retain: %d %v", status, out)
		}
		return out["session_id"].(string)
	}
	mine, theirs := retain(auth.SeedUserID), retain(colleague)
	if mine == theirs {
		t.Fatal("two users share one session")
	}
	// Naming the other user's session by its id does not open it either.
	status, out := registryDo(t, f.ts, http.MethodPost, "/v1/memories", map[string]any{"content": "hello", "session_id": mine})
	if status != http.StatusConflict {
		t.Fatalf("writing into another user's session = %d %v, want 409", status, out)
	}
}
