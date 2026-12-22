// Package migrate applies the embedded SQL schema to PostgreSQL.
// The files under sql/ are the only definition of the schema; this package
// sequences them and records the ledger.
package migrate

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strconv"
)

//go:embed sql/*.sql
var embedded embed.FS

// File is one migration read from the embedded filesystem.
type File struct {
	Version  int
	Name     string
	Body     string
	Checksum string
}

// Result reports which versions this run applied.
type Result struct {
	Applied []int
}

// AppliedMigration is one row of the ledger.
type AppliedMigration struct {
	Version  int
	Checksum string
}

// DB is the database half of the runner; tests replace it.
type DB interface {
	// Applied returns the ledger rows in schema_migrations.
	Applied(ctx context.Context) ([]AppliedMigration, error)
	// Apply executes one file and records its version atomically.
	Apply(ctx context.Context, f File) error
}

var fileRe = regexp.MustCompile(`^(\d{4})_([a-z0-9_]+)\.sql$`)

// Latest is the highest migration version this binary ships, or 0
// when none can be read. Readiness and doctor compare the database against it.
func Latest() int {
	files, err := Files()
	if err != nil || len(files) == 0 {
		return 0
	}
	return files[len(files)-1].Version
}

// Files lists migrations in version order.
func Files() ([]File, error) {
	entries, err := fs.ReadDir(embedded, "sql")
	if err != nil {
		return nil, fmt.Errorf("read migrations: %w", err)
	}
	var out []File
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		m := fileRe.FindStringSubmatch(e.Name())
		if m == nil {
			return nil, fmt.Errorf("migration %q does not match NNNN_name.sql", e.Name())
		}
		version, err := strconv.Atoi(m[1])
		if err != nil {
			return nil, fmt.Errorf("migration %q: %w", e.Name(), err)
		}
		body, err := embedded.ReadFile("sql/" + e.Name())
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(body)
		out = append(out, File{
			Version:  version,
			Name:     m[2],
			Body:     string(body),
			Checksum: hex.EncodeToString(sum[:]),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	for i, f := range out {
		if want := i + 1; f.Version != want {
			return nil, fmt.Errorf("migration %04d_%s breaks the contiguous version set: expected %04d", f.Version, f.Name, want)
		}
	}
	return out, nil
}

// Run applies every missing migration in order and refuses to run when the
// ledger disagrees with the files: a modified migration or a version the
// binary does not ship is an operator error, not something to paper over.
func Run(ctx context.Context, db DB) (Result, error) {
	files, err := Files()
	if err != nil {
		return Result{}, err
	}
	return apply(ctx, db, files)
}

func apply(ctx context.Context, db DB, files []File) (Result, error) {
	applied, err := db.Applied(ctx)
	if err != nil {
		return Result{}, err
	}
	shipped := make(map[int]File, len(files))
	for _, f := range files {
		shipped[f.Version] = f
	}
	done := make(map[int]bool, len(applied))
	for _, a := range applied {
		f, ok := shipped[a.Version]
		if !ok {
			return Result{}, fmt.Errorf("database has migration %04d but this binary ships up to %04d", a.Version, len(files))
		}
		if a.Checksum != f.Checksum {
			return Result{}, fmt.Errorf("migration %04d_%s changed after it was applied (database %s, binary %s)", f.Version, f.Name, a.Checksum, f.Checksum)
		}
		done[a.Version] = true
	}
	var res Result
	for _, f := range files {
		if done[f.Version] {
			continue
		}
		if err := db.Apply(ctx, f); err != nil {
			return res, fmt.Errorf("apply migration %04d_%s: %w", f.Version, f.Name, err)
		}
		res.Applied = append(res.Applied, f.Version)
	}
	return res, nil
}

// ContiguousTop is the highest version reachable from 1 without a gap. A
// database that somehow has 0001..0005 and 0010 reports 5, so readiness and
// doctor treat it as stale instead of trusting max(version).
func ContiguousTop(applied []AppliedMigration) int {
	seen := make(map[int]bool, len(applied))
	for _, a := range applied {
		seen[a.Version] = true
	}
	top := 0
	for seen[top+1] {
		top++
	}
	return top
}

// Missing lists shipped versions the ledger does not contain, in order.
func Missing(applied []AppliedMigration, files []File) []int {
	seen := make(map[int]bool, len(applied))
	for _, a := range applied {
		seen[a.Version] = true
	}
	var out []int
	for _, f := range files {
		if !seen[f.Version] {
			out = append(out, f.Version)
		}
	}
	return out
}
