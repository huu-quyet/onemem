package migrate

import (
	"context"
	"strings"
	"testing"
)

func TestFilesOrder(t *testing.T) {
	files, err := Files()
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no migrations")
	}
	for i, f := range files {
		if f.Version != i+1 {
			t.Fatalf("files[%d].Version = %d, want %d", i, f.Version, i+1)
		}
		if len(f.Checksum) != 64 {
			t.Fatalf("bad checksum %q", f.Checksum)
		}
		if f.Body == "" {
			t.Fatalf("empty body for %s", f.Name)
		}
	}
}

// fakeDB implements DB without touching a real database.
type fakeDB struct {
	applied []AppliedMigration
	ran     []File
}

func (f *fakeDB) Applied(_ context.Context) ([]AppliedMigration, error) { return f.applied, nil }
func (f *fakeDB) Apply(_ context.Context, fl File) error {
	f.ran = append(f.ran, fl)
	return nil
}

func TestRunRefusesChecksumMismatch(t *testing.T) {
	files := []File{{Version: 1, Name: "init", Checksum: "a"}, {Version: 2, Name: "next", Checksum: "b"}}
	db := &fakeDB{applied: []AppliedMigration{
		{Version: 1, Checksum: "a"},
		{Version: 2, Checksum: "edited"},
	}}
	_, err := apply(context.Background(), db, files)
	if err == nil {
		t.Fatal("expected a checksum mismatch error, got nil")
	}
	if !strings.Contains(err.Error(), "changed after it was applied") {
		t.Fatalf("error = %v, want it to mention the applied file changed", err)
	}
}

func TestRunRefusesUnshippedVersion(t *testing.T) {
	files := []File{{Version: 1, Name: "init", Checksum: "a"}}
	db := &fakeDB{applied: []AppliedMigration{
		{Version: 1, Checksum: "a"},
		{Version: 2, Checksum: "b"},
	}}
	_, err := apply(context.Background(), db, files)
	if err == nil {
		t.Fatal("expected an unshipped-version error, got nil")
	}
	if !strings.Contains(err.Error(), "this binary ships up to") {
		t.Fatalf("error = %v, want it to mention the shipped range", err)
	}
}

func TestContiguousTopDetectsGap(t *testing.T) {
	applied := []AppliedMigration{
		{Version: 1}, {Version: 2}, {Version: 3}, {Version: 10},
	}
	if got := ContiguousTop(applied); got != 3 {
		t.Fatalf("ContiguousTop = %d, want 3", got)
	}
	if got := ContiguousTop([]AppliedMigration{{Version: 1}, {Version: 2}}); got != 2 {
		t.Fatalf("ContiguousTop(dense) = %d, want 2", got)
	}
	if got := ContiguousTop(nil); got != 0 {
		t.Fatalf("ContiguousTop(empty) = %d, want 0", got)
	}
}
