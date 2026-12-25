package cache

import (
	"strings"
	"testing"
)

// Two servers on one machine share the default directory, and the lock of the file
// is all the second one sees.
func TestBboltNamesTheDirectoryAnotherServerHolds(t *testing.T) {
	dir := t.TempDir()
	first, err := NewBbolt(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	_, err = NewBbolt(dir)
	if err == nil || !strings.Contains(err.Error(), dir) || !strings.Contains(err.Error(), "ONEMEM_CACHE_DIR") {
		t.Fatalf("err = %v", err)
	}
}
