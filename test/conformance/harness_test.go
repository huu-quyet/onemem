// Package conformance holds the field-level OpenAPI drift test: it compares
// docs/openapi.yaml with the Go structs the hub decodes requests into and
// encodes responses from. Any client, in any language or framework, codes
// against that document, so drift there breaks every integration at once.
package conformance

import (
	"os"
	"path/filepath"
	"testing"
)

// repoPath resolves a path from the repository root.
func repoPath(t *testing.T, parts ...string) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 6; i++ {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return filepath.Join(append([]string{dir}, parts...)...)
		}
		dir = filepath.Dir(dir)
	}
	t.Fatal("repository root not found")
	return ""
}
