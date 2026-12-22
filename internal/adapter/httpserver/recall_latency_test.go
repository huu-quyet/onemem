package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/adapter/cache"
	"github.com/huu-quyet/onemem/internal/domain/policy"
)

// TestRecallLatencyProfile measures the recall hot path. It is opt-in because
// it seeds a database and sleeps inside a stub reranker; run it with
// ONEMEM_LATENCY=1 go test ./internal/adapter/httpserver -run TestRecallLatencyProfile -v
func TestRecallLatencyProfile(t *testing.T) {
	if os.Getenv("ONEMEM_LATENCY") == "" {
		t.Skip("set ONEMEM_LATENCY=1 to measure the recall hot path")
	}
	const seed = 60
	const samples = 40

	seedDB := func(t *testing.T, c cache.Cache, opts ...func(*Server)) *httptest.Server {
		opts = append(opts, func(s *Server) {
			s.cfg.RateLimitUserRPS = 10000
			s.cfg.RateLimitUserBurst = 10000
			s.cfg.RateLimitIPRPS = 10000
			s.cfg.RateLimitIPBurst = 10000
		})
		ts, _ := newTestServerAt(t, c, 0, opts...)
		sessionID := uuid.Must(uuid.NewV7()).String()
		hostID := "host-" + sessionID
		startSession(t, ts, sessionID, hostID)
		for i := 0; i < seed; i++ {
			seedTurn(t, ts, sessionID, hostID, "alpha note number "+uuid.Must(uuid.NewV7()).String(), int64(i+2))
		}
		return ts
	}

	measure := func(t *testing.T, ts *httptest.Server, query func(i int) string) []time.Duration {
		out := make([]time.Duration, 0, samples)
		for i := 0; i < samples; i++ {
			body, _ := json.Marshal(map[string]any{"query": query(i), "budget_tokens": 4000})
			start := time.Now()
			resp, err := http.Post(ts.URL+"/v1/recall", "application/json", bytes.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("recall: %d", resp.StatusCode)
			}
			out = append(out, time.Since(start))
		}
		return out
	}

	report := func(name string, ds []time.Duration) {
		sorted := append([]time.Duration(nil), ds...)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
		var sum float64
		for _, d := range ds {
			sum += float64(d.Microseconds()) / 1000
		}
		mean := sum / float64(len(ds))
		var sq float64
		for _, d := range ds {
			delta := float64(d.Microseconds())/1000 - mean
			sq += delta * delta
		}
		p50 := sorted[len(sorted)/2]
		p95 := sorted[int(math.Ceil(0.95*float64(len(sorted))))-1]
		t.Logf("LATENCY %s mean_ms=%.2f stddev_ms=%.2f p50_ms=%.2f p95_ms=%.2f",
			name, mean, math.Sqrt(sq/float64(len(ds))), float64(p50.Microseconds())/1000, float64(p95.Microseconds())/1000)
	}

	t.Run("baseline", func(t *testing.T) {
		ts := seedDB(t, cache.NewNop())
		report("baseline", measure(t, ts, func(int) string { return "alpha" }))
	})

	t.Run("rerank", func(t *testing.T) {
		stub := &slowStubReranker{delay: 20 * time.Millisecond}
		ts := seedDB(t, cache.NewNop(), withPolicy(func(p *policy.Policy) {
			p.Retrieval.Rerank = &policy.RerankPolicy{Enabled: true, TopIn: 20, TopOut: 8, TimeoutMS: 150}
		}), func(s *Server) { s.WithReranker(stub) })
		report("rerank", measure(t, ts, func(int) string { return "alpha" }))
	})

	t.Run("c6hit", func(t *testing.T) {
		ts := seedDB(t, cache.NewLRU(256), withPolicy(func(p *policy.Policy) {
			p.Retrieval.C6 = &policy.SemanticCachePolicy{Enabled: true}
		}))
		recallFull(t, ts, "alpha") // warm
		report("c6_hit", measure(t, ts, func(int) string { return "alpha" }))
	})

	t.Run("c6miss", func(t *testing.T) {
		ts := seedDB(t, cache.NewLRU(256), withPolicy(func(p *policy.Policy) {
			p.Retrieval.C6 = &policy.SemanticCachePolicy{Enabled: true}
		}))
		report("c6_miss", measure(t, ts, func(i int) string {
			return "alpha " + uuid.Must(uuid.NewV7()).String()
		}))
	})
}

type slowStubReranker struct{ delay time.Duration }

func (s *slowStubReranker) Model() string { return "stub-rerank" }

func (s *slowStubReranker) Rerank(ctx context.Context, _ string, docs []string) ([]float64, error) {
	select {
	case <-time.After(s.delay):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	out := make([]float64, len(docs))
	for i := range out {
		out[i] = float64(len(docs) - i)
	}
	return out, nil
}
