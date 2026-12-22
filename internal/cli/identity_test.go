package cli

import (
	"strings"
	"testing"
	"time"
)

func TestParseTTL(t *testing.T) {
	cases := []struct {
		in   string
		want time.Duration
	}{
		{"", 0},
		{"0", 0},
		{"30", 30 * 24 * time.Hour},
		{"12h", 12 * time.Hour},
		{"90d", 90 * 24 * time.Hour},
		{"2w", 14 * 24 * time.Hour},
	}
	for _, tc := range cases {
		got, err := parseTTL(tc.in)
		if err != nil {
			t.Fatalf("parseTTL(%q): %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("parseTTL(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
	if _, err := parseTTL("nope"); err == nil {
		t.Fatal("invalid ttl accepted")
	}
}

func TestAdminCommandsRefuseOtherModes(t *testing.T) {
	t.Setenv("ONEMEM_AUTH_MODE", "embedded")
	dbURL := ""
	_, err := openAdmin(&dbURL)
	if err == nil || !strings.Contains(err.Error(), "mode_not_supported") {
		t.Fatalf("err = %v", err)
	}
}
