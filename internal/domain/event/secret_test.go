package event_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/huu-quyet/onemem/internal/domain/event"
)

func TestDetectSecret(t *testing.T) {
	jwt := "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.c2lnbmF0dXJlLXNpZ25hdHVyZQ"
	cases := []struct {
		name string
		text string
		want string
	}{
		{"openai", "key=sk-" + strings.Repeat("a", 24), "openai_key"},
		{"github", "token ghp_" + strings.Repeat("b", 24), "github_pat"},
		{"aws", "AKIAIOSFODNN7EXAMPLE", "aws_access_key"},
		{"pem", "-----BEGIN RSA PRIVATE KEY-----", "private_key"},
		{"jwt", jwt, "jwt"},
		{"uuid", "0190f3a2-1000-7c4e-9b21-000000000001", ""},
		{"sha256", strings.Repeat("a", 64), ""},
		{"task name", "task-0190f3a2-1000-7c4e-9b21-000000000001", ""},
		{"prose", "remember that the build uses Go 1.27", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, found := event.DetectSecret(tc.text)
			if tc.want == "" {
				if found {
					t.Fatalf("unexpected secret kind %q", got)
				}
				return
			}
			if !found || got != tc.want {
				t.Fatalf("DetectSecret = %q,%v want %q,true", got, found, tc.want)
			}
		})
	}
}

func TestSecretInEvent(t *testing.T) {
	ev := &event.Event{Content: strPtr("token: ghp_" + strings.Repeat("c", 24))}
	field, kind, found := event.SecretInEvent(ev)
	if !found || field != "content" || kind != "github_pat" {
		t.Fatalf("SecretInEvent = %q,%q,%v", field, kind, found)
	}
}

// The journal stores every field, so a credential in any of them is refused, and
// the error names the field without repeating the value.
func TestSecretInAnyField(t *testing.T) {
	token := "ghp_" + strings.Repeat("c", 24)
	for want, ev := range map[string]event.Event{
		"extra.x-metadata.auth.token": {Extra: map[string]json.RawMessage{"x-metadata": json.RawMessage(`{"auth":{"token":"` + token + `"}}`)}},
		"extra.x-metadata":            {Extra: map[string]json.RawMessage{"x-metadata": json.RawMessage(`{"` + token + `":1}`)}},
		"tool.error":                  {Tool: &event.Tool{Error: &token}},
		"note.tags":                   {Note: &event.Note{Tags: []string{"ok", token}}},
		"decision.alternatives":       {Decision: &event.Decision{Alternatives: []string{token}}},
		"decision.scope":              {Decision: &event.Decision{Scope: token}},
		"content_ref.uri":             {ContentRef: &event.ContentRef{URI: "https://x/?t=" + token}},
		"session.cwd":                 {Session: &event.Session{Cwd: "/tmp/" + token}},
	} {
		field, _, found := event.SecretInEvent(&ev)
		if !found || field != want {
			t.Errorf("SecretInEvent = %q, %v, want %q", field, found, want)
		}
	}
	clean := event.Event{
		EventID: event.NewUUIDv7(), TenantID: event.NewUUIDv7(), SessionID: event.NewUUIDv7(), TurnID: "task-" + event.NewUUIDv7(),
		ContentRef: &event.ContentRef{URI: "s3://bucket/key", Sha256: strings.Repeat("a", 64)},
		Extra:      map[string]json.RawMessage{"x-exp.scope_key": json.RawMessage(`"prj_0123456789abcdef"`)},
	}
	if field, kind, found := event.SecretInEvent(&clean); found {
		t.Errorf("ids and hashes read as a %s in %q", kind, field)
	}
}

func strPtr(s string) *string { return &s }
