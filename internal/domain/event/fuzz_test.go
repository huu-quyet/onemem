package event_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/huu-quyet/onemem/internal/domain/event"
)

func FuzzParse(f *testing.F) {
	paths, _ := filepath.Glob(filepath.Join(fixturesDir, "*.json"))
	for _, p := range paths {
		if raw, err := os.ReadFile(p); err == nil {
			f.Add(raw)
		}
	}
	f.Add([]byte(`{}`))
	f.Add([]byte(`{"schema_version":1}`))
	f.Add([]byte(`not json`))

	f.Fuzz(func(t *testing.T, raw []byte) {
		ev, err := event.Parse(raw, event.Options{Replay: true})
		if err != nil {
			var ve *event.Error
			if !errors.As(err, &ve) {
				t.Fatalf("non-contract error for %q: %v", raw, err)
			}
			if ve.Code == "" {
				t.Fatalf("empty code for %q", raw)
			}
			return
		}
		if ev == nil {
			t.Fatalf("nil event without error for %q", raw)
		}
		if ev.SchemaVersion != 1 {
			t.Fatalf("accepted schema_version %d", ev.SchemaVersion)
		}
	})
}
