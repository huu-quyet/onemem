// Package export writes a read-only, human- and script-readable copy of one
// tenant's memory. It is not a backup and never imports.
package export

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
)

// Options configures one export run.
type Options struct {
	Format string // "markdown" or "json"
	OutDir string
}

// Run exports facts, events and the active profile for the scope.
func Run(ctx context.Context, st Store, scope domain.Scope, opt Options) (int, error) {
	if opt.Format != "markdown" && opt.Format != "json" {
		return 0, fmt.Errorf("export: format must be markdown or json")
	}
	if opt.OutDir == "" {
		opt.OutDir = filepath.Join("exports", time.Now().UTC().Format("20060102T150405Z"))
	}
	if err := os.MkdirAll(opt.OutDir, 0o700); err != nil {
		return 0, fmt.Errorf("export: create dir: %w", err)
	}
	facts, err := st.ListFacts(ctx, scope)
	if err != nil {
		return 0, err
	}
	sessions, err := st.ListSessions(ctx, scope)
	if err != nil {
		return 0, err
	}
	written := 0

	switch opt.Format {
	case "markdown":
		for _, f := range facts {
			name := filepath.Join(opt.OutDir, f.ID+".md")
			body := fmt.Sprintf("---\nid: %s\nkind: %s\nvalid_from: %s\nconfidence: %.2f\n---\n%s\n",
				f.ID, f.Kind, f.ValidFrom.UTC().Format(time.RFC3339), f.Confidence, f.Statement)
			if err := writeFile(name, body); err != nil {
				return written, err
			}
			written++
		}
	case "json":
		var all []json.RawMessage
		for _, s := range sessions {
			evs, err := st.EventsBySession(ctx, scope, s.ID)
			if err != nil {
				return written, err
			}
			for i := range evs {
				b, err := json.Marshal(evs[i])
				if err != nil {
					return written, err
				}
				all = append(all, b)
			}
		}
		var buf []byte
		for _, b := range all {
			buf = append(buf, b...)
			buf = append(buf, '\n')
		}
		if err := writeFile(filepath.Join(opt.OutDir, "events.jsonl"), string(buf)); err != nil {
			return written, err
		}
		written++
		fb, err := json.MarshalIndent(facts, "", "  ")
		if err != nil {
			return written, err
		}
		if err := writeFile(filepath.Join(opt.OutDir, "facts.json"), string(fb)+"\n"); err != nil {
			return written, err
		}
		written++
		prof, ok, err := st.ActiveProfile(ctx, scope)
		if err != nil {
			return written, fmt.Errorf("export: read profile: %w", err)
		}
		if ok {
			pb, _ := json.MarshalIndent(prof, "", "  ")
			if err := writeFile(filepath.Join(opt.OutDir, "profile.json"), string(pb)+"\n"); err != nil {
				return written, err
			}
			written++
		}
	}
	return written, nil
}

func writeFile(path, body string) error {
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		return fmt.Errorf("export: write %s: %w", filepath.Base(path), err)
	}
	return nil
}
