package event_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/huu-quyet/onemem/internal/domain/event"
)

const fixturesDir = "../../../docs/fixtures"

func loadFixtures(t *testing.T) map[string]map[string]any {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(fixturesDir, "*.json"))
	if err != nil {
		t.Fatalf("glob fixtures: %v", err)
	}
	if len(paths) == 0 {
		t.Fatalf("no fixtures under %s", fixturesDir)
	}
	out := make(map[string]map[string]any, len(paths))
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("fixture %s is not a JSON object: %v", p, err)
		}
		out[filepath.Base(p)] = m
	}
	return out
}

func TestFixturesValidate(t *testing.T) {
	fixtures := loadFixtures(t)
	if len(fixtures) != 11 {
		t.Fatalf("expected 11 fixtures, got %d", len(fixtures))
	}
	// Replay skips wall-clock skew so the golden set stays stable.
	for name := range fixtures {
		raw, err := os.ReadFile(filepath.Join(fixturesDir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if _, err := event.Parse(raw, event.Options{Replay: true}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestFixtureNegative(t *testing.T) {
	fixtures := loadFixtures(t)
	base := fixtures["event-session-start.json"]
	if base == nil {
		t.Fatal("missing event-session-start.json")
	}

	cases := []struct {
		name string
		code string
		edit func(m map[string]any)
	}{
		{
			name: "schema version",
			code: event.CodeUnsupportedSchemaVersion,
			edit: func(m map[string]any) { m["schema_version"] = 2 },
		},
		{
			name: "unknown kind",
			code: event.CodeUnsupportedKind,
			edit: func(m map[string]any) { m["kind"] = "bogus" },
		},
		{
			name: "missing user",
			code: event.CodeMissingField,
			edit: func(m map[string]any) { delete(m, "user_id") },
		},
		{
			name: "bad agent",
			code: event.CodeInvalidField,
			edit: func(m map[string]any) { m["agent_id"] = "Not An Agent" },
		},
		{
			name: "nonzero branch",
			code: event.CodeInvalidField,
			edit: func(m map[string]any) { m["branch_id"] = "0190f3a2-0001-7c4e-9b21-000000000099" },
		},
		{
			name: "content too large",
			code: event.CodeContentTooLarge,
			edit: func(m map[string]any) { m["content"] = strings.Repeat("a", 262145) },
		},
		{
			name: "bad extra key",
			code: event.CodeInvalidField,
			edit: func(m map[string]any) { m["extra"] = map[string]any{"badkey": "x"} },
		},
		{
			name: "envelope too large",
			code: event.CodeInvalidField,
			edit: func(m map[string]any) {
				m["extra"] = map[string]any{"host.blob": strings.Repeat("a", 9000)}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := deepCopy(t, base)
			tc.edit(m)
			raw, err := json.Marshal(m)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			_, err = event.Parse(raw, event.Options{Replay: true})
			if err == nil {
				t.Fatal("expected validation error")
			}
			var ve *event.ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("expected ValidationError, got %T: %v", err, err)
			}
			if ve.Code != tc.code {
				t.Fatalf("code = %s, want %s (%v)", ve.Code, tc.code, ve)
			}
		})
	}
}

func deepCopy(t *testing.T, m map[string]any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal copy: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal copy: %v", err)
	}
	return out
}
