package event_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/huu-quyet/onemem/internal/domain/event"
)

func TestRedact(t *testing.T) {
	cases := []struct {
		name  string
		in    string
		want  string
		kinds []string
	}{
		{
			name:  "email",
			in:    "reach me at quyet@example.com",
			want:  "reach me at [redacted:email]",
			kinds: []string{"email"},
		},
		{
			name:  "phone",
			in:    "call +84 912 345 678 when done",
			want:  "call [redacted:phone] when done",
			kinds: []string{"phone"},
		},
		{
			name:  "credential",
			in:    "export KEY=sk-" + strings.Repeat("d", 24),
			want:  "export KEY=[redacted:credential]",
			kinds: []string{"credential"},
		},
		{
			name: "inline code untouched",
			in:   "xem `user@example.com` trong config",
			want: "xem `user@example.com` trong config",
		},
		{
			name:  "fenced block untouched",
			in:    "```\nuser@example.com\n```\n",
			want:  "```\nuser@example.com\n```\n",
			kinds: nil,
		},
		{
			name: "plain text",
			in:   "nothing sensitive here",
			want: "nothing sensitive here",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, kinds := event.Redact(tc.in)
			if got != tc.want {
				t.Fatalf("Redact = %q want %q", got, tc.want)
			}
			if !reflect.DeepEqual(kinds, tc.kinds) {
				t.Fatalf("kinds = %v want %v", kinds, tc.kinds)
			}
			again, _ := event.Redact(got)
			if again != got {
				t.Fatalf("not idempotent: %q -> %q", got, again)
			}
		})
	}
}
