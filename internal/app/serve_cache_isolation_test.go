package app

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// TestDiskCacheBelongsToOneDatabase recreates the database behind a server that
// keeps its cache directory. Embedded mode reuses fixed tenant and user ids, so
// without the database's own identity in the cache keys the new, empty database
// would answer with the memories of the old one.
func TestDiskCacheBelongsToOneDatabase(t *testing.T) {
	t.Setenv("ONEMEM_AUTH_MODE", "embedded")
	t.Setenv("ONEMEM_CACHE_DIR", t.TempDir())
	t.Setenv("ONEMEM_DATA_DIR", t.TempDir())
	const secret = "The staging password vault moved to Hanoi."
	recall := map[string]any{"query": "staging vault Hanoi"}

	runServer(t, testpg.DSN(t), func(base string) {
		post(t, base+"/v1/memories", map[string]any{"agent_id": "planner", "session_id": "s1", "content": secret})
		if got := post(t, base+"/v1/recall", recall); !mentions(got, secret) {
			t.Fatalf("the first database does not recall its own memory: %v", got)
		}
	})
	runServer(t, testpg.DSN(t), func(base string) {
		// One write brings the new database to the epoch the old one had.
		post(t, base+"/v1/memories", map[string]any{"agent_id": "planner", "session_id": "s1", "content": "Unrelated."})
		if got := post(t, base+"/v1/recall", recall); mentions(got, secret) {
			t.Fatalf("a new database answered with the old one's memory: %v", got)
		}
	})
}

func mentions(body map[string]any, text string) bool {
	b, _ := json.Marshal(body)
	return strings.Contains(string(b), text)
}

// runServer serves one database until use returns, then stops it cleanly.
func runServer(t *testing.T, dsn string, use func(base string)) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	cfg, err := config.Load(config.Overrides{ListenAddr: addr, DBURL: dsn})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Serve(ctx, Options{Config: cfg, Policy: policy.Default(), PolicyVersion: "test"})
	}()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve = %v", err)
		}
	}()
	eventually(t, "server ready", func() bool {
		resp, err := http.Get("http://" + addr + "/readyz")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
	use("http://" + addr)
}
