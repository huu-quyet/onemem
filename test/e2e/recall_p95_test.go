package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/cache"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// TestRecallP95HitAndMiss records the absolute recall latency with a warm C3
// (hit) and with an unseen query (miss). They are different paths: a hit is one
// cache read, a miss fans out to the lexical, journal and vector sources. Run
// with -v to see the numbers; the assertions mirror docs/testing.md §11.
func TestRecallP95HitAndMiss(t *testing.T) {
	ctx := context.Background()
	path := testpg.DSN(t)
	cfg := config.Config{AuthMode: config.ModeEmbedded, DBURL: path, DataDir: t.TempDir(), MaxBodyBytes: 8 << 20}
	st, err := postgres.Open(ctx, path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	a, err := auth.Embedded(ctx, st, "local", "local")
	if err != nil {
		t.Fatalf("auth: %v", err)
	}
	h := newHarnessWithCache(t, cfg, st, a, "", cache.NewLRU(512))

	s := newSession(auth.SeedTenantID, auth.SeedUserID, "claude-code")
	status, r := h.postEvents(startEvent(s, "startup"))
	mustStatus(t, status, 200, "session_start")
	mustAccepted(t, r, 1)

	// A corpus large enough that a miss has real work to do.
	for batch := 0; batch < 3; batch++ {
		evs := make([]event.Event, 0, 100)
		for i := 0; i < 100; i++ {
			evs = append(evs, turnEvent(s, event.RoleUser,
				fmt.Sprintf("recall corpus turn %d about latency probes and PostgreSQL", batch*100+i)))
		}
		status, r = h.postEvents(evs...)
		mustStatus(t, status, 200, "corpus")
		mustAccepted(t, r, len(evs))
	}

	var hit, miss []time.Duration
	for i := 0; i < 30; i++ {
		q := fmt.Sprintf("recall latency probe alpha %d", i)
		d, c3 := timedRecall(t, h, q)
		miss = append(miss, d)
		if c3 != "miss" {
			t.Fatalf("first recall cache = %q, want miss", c3)
		}
		d, c3 = timedRecall(t, h, q)
		hit = append(hit, d)
		if c3 != "hit" {
			t.Fatalf("second recall cache = %q, want hit", c3)
		}
	}
	hitP95, missP95 := p95(hit), p95(miss)
	t.Logf("recall p95: hit=%s miss=%s over 30 samples each",
		hitP95.Round(100*time.Microsecond), missP95.Round(100*time.Microsecond))
	if missP95 > 100*time.Millisecond {
		t.Fatalf("recall miss p95 = %s, want <= 100ms", missP95)
	}
	if hitP95 > 100*time.Millisecond {
		t.Fatalf("recall hit p95 = %s, want <= 100ms", hitP95)
	}
}

func timedRecall(t *testing.T, h *harness, query string) (time.Duration, string) {
	t.Helper()
	started := time.Now()
	status, body := h.do(http.MethodPost, "/v1/recall", map[string]any{
		"query": query, "budget_tokens": 4000, "include_context": true,
	})
	if status != http.StatusOK {
		t.Fatalf("recall: %d", status)
	}
	elapsed := time.Since(started)
	var r recallResponse
	if err := json.Unmarshal(body, &r); err != nil {
		t.Fatalf("recall decode: %v", err)
	}
	return elapsed, r.Cache.C3
}

func p95(d []time.Duration) time.Duration {
	sorted := append([]time.Duration(nil), d...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	idx := int(float64(len(sorted)) * 0.95)
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}
