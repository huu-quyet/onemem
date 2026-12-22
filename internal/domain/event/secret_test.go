package event_test

import (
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

func strPtr(s string) *string { return &s }
