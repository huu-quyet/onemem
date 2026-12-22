package httpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"

	"github.com/huu-quyet/onemem/internal/adapter/cache"
	"github.com/huu-quyet/onemem/internal/domain/policy"
)

// switchableSource is a tenant policy table a test can rewrite between requests.
type switchableSource struct {
	mu  sync.Mutex
	raw []byte
}

func (s *switchableSource) TenantPolicy(context.Context, string) ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.raw, s.raw != nil, nil
}

func (s *switchableSource) set(t *testing.T, mutate func(*policy.Policy)) {
	t.Helper()
	p := policy.Default()
	mutate(&p)
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.raw = raw
	s.mu.Unlock()
}

// A policy change must change policy_version, which is part of the C2 key, so
// the next recall re-renders instead of serving a block built under old rules.
func TestPolicyChangeMissesColdCache(t *testing.T) {
	src := &switchableSource{}
	src.set(t, func(p *policy.Policy) { p.Project = "before" })
	c := cache.NewLRU(0)
	ts, _ := newTestServerAt(t, c, 0, func(s *Server) { s.WithTenantPolicies(src, 0) })
	postEventsJSON(t, ts, eventsBody(t, claudeFixtures(t)))

	body := map[string]any{"query": "PostgreSQL", "include_context": true}
	postJSON(t, ts, "/v1/recall", body)
	if resp, _ := postJSON(t, ts, "/v1/recall", body); resp.StatusCode != http.StatusOK {
		t.Fatalf("recall status %d", resp.StatusCode)
	}
	warm := c.Stats()
	if warm.Hits == 0 {
		t.Fatalf("identical recall under one policy must hit C2: %+v", warm)
	}

	src.set(t, func(p *policy.Policy) { p.Project = "after" })
	postJSON(t, ts, "/v1/recall", body)
	changed := c.Stats()
	if changed.Hits != warm.Hits {
		t.Fatalf("recall after a policy change hit the old cold render: hits %d -> %d", warm.Hits, changed.Hits)
	}
	if changed.Sets <= warm.Sets {
		t.Fatalf("recall after a policy change did not store a new cold render: %+v", changed)
	}
}
