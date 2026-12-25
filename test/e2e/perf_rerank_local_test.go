package e2e

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"sort"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/httpserver"
	"github.com/huu-quyet/onemem/internal/adapter/modelclient"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
	"github.com/huu-quyet/onemem/internal/usecase/embedding"
	"github.com/huu-quyet/onemem/internal/usecase/retrieve"
)

const (
	// rerankP95Ceiling is the ceiling for recall p95 with a rerank stage.
	rerankP95Ceiling = 150 * time.Millisecond
	// localRerankSamples is the number of measured sequential recalls per series;
	// p95 is the 95th ordered sample.
	localRerankSamples = 100
	// maxRerankFallbackShare bounds how many measured recalls may report
	// rerank_disabled. A fallback still pays the deadline but returns the fused
	// order, so a p95 made of fallbacks would not be a rerank measurement.
	maxRerankFallbackShare = 0.05
)

// TestPerfRecallLocalRerank measures recall p95 with a real cross-encoder on
// the TestPerfRecall corpus (10k turns, 2k notes, 200 entities, 50 skills,
// 50 procedures). It is opt-in because it needs a model server:
//
//	ONEMEM_PERF_LOCAL_RERANK=1 with ONEMEM_RERANK_* configured, and
//	ONEMEM_PERF_LOCAL_EMBED=1 with ONEMEM_EMBEDDING_* (incl. _DIM) to add the
//	vector source and the query embedding to the measured path.
//
// Every sample is a distinct query, so neither the hub nor the model server
// can answer from a cache, and every request renders context, so the registry
// selection is on the measured path too.
func TestPerfRecallLocalRerank(t *testing.T) {
	if testing.Short() {
		t.Skip("perf test skipped in -short mode")
	}
	if os.Getenv("ONEMEM_PERF_LOCAL_RERANK") != "1" {
		t.Skip("set ONEMEM_PERF_LOCAL_RERANK=1 and ONEMEM_RERANK_* to measure a real reranker")
	}
	models, err := config.LoadModels()
	if err != nil {
		t.Fatalf("load models: %v", err)
	}
	reranker := localReranker(t, models)
	var embedder llm.Embedder
	if os.Getenv("ONEMEM_PERF_LOCAL_EMBED") == "1" {
		embedder = localEmbedder(t, models)
	}

	ctx := context.Background()
	path := testpg.DSN(t)
	if embedder != nil {
		admin, err := postgres.OpenAdmin(ctx, path)
		if err != nil {
			t.Fatalf("open admin: %v", err)
		}
		if _, err := admin.SetIndexMeta(ctx, embedder.Model(), embedder.Dim(), false); err != nil {
			t.Fatalf("init index: %v", err)
		}
		admin.Close(ctx)
	}
	st, err := postgres.Open(ctx, path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	a, err := auth.Embedded(ctx, st, "local", "local")
	if err != nil {
		t.Fatalf("auth: %v", err)
	}
	cfg := config.Config{AuthMode: config.ModeEmbedded, DBURL: path, DataDir: t.TempDir(), MaxBodyBytes: 8 << 20}

	// Two servers over one store: the shipped default policy (no rerank) and
	// the same policy with the rerank stage at its documented defaults.
	base := policy.Default()
	withRerank := policy.Default()
	withRerank.Retrieval.Rerank = &policy.RerankPolicy{Enabled: true}
	plain := localPerfHarness(t, cfg, st, a, base, embedder, nil)
	reranked := localPerfHarness(t, cfg, st, a, withRerank, embedder, reranker)

	s := newSession(auth.SeedTenantID, auth.SeedUserID, "claude-code")
	if status, r := plain.postEvents(startEvent(s, "startup")); status != 200 {
		t.Fatalf("start: %d %+v", status, r)
	}
	ingestLatency(t, plain, s)
	if err := seedRegistries(ctx, t, path, perfEntities, perfSkills, perfProcedures); err != nil {
		t.Fatalf("seed registries: %v", err)
	}
	if embedder != nil {
		facts, err := embedding.New(st, embedder, 64).Backfill(ctx)
		if err != nil {
			t.Fatalf("embed facts: %v", err)
		}
		registry, err := embedding.NewRegistry(st, embedder, 64).Backfill(ctx)
		if err != nil {
			t.Fatalf("embed registry: %v", err)
		}
		t.Logf("embedded %d facts and %d registry rows (%d failed)", facts.Embedded, registry.Embedded, facts.Failed+registry.Failed)
	}

	t.Logf("reranker %s, top_in %d, top_out %d, timeout %v, max_doc_chars %d, embedder %v",
		reranker.Model(), withRerank.Retrieval.Rerank.In(), withRerank.Retrieval.Rerank.Out(),
		withRerank.Retrieval.Rerank.Timeout(), withRerank.Retrieval.Rerank.DocChars(), embedderName(embedder))

	// The asserted series uses the query of TestPerfRecall ("PostgreSQL"),
	// made distinct per sample by a note number so no layer can serve a cached
	// answer. The broad series asks multi-term questions whose common words
	// ("number", "conversation", "history") occur in every synthetic event; it
	// is logged, not asserted, because its cost is the lexical any-term
	// widening over the whole corpus, which is the same with and without rerank.
	section11 := func(i int) string { return fmt.Sprintf("PostgreSQL %d", (i*37)%perfFacts) }
	broad := func(i int) string {
		if i%2 == 0 {
			return fmt.Sprintf("which storage choice did event number %d record for PostgreSQL", (i*37)%perfFacts)
		}
		return fmt.Sprintf("what was conversation history number %d about", (i*131)%perfTurns)
	}
	off, on := measureLocalPair(t, plain, reranked, "section11", section11)
	t.Logf("TestPerfRecall query, recall without rerank: p50=%v p95=%v degraded=%v", off.p50, off.p95, off.degraded)
	t.Logf("TestPerfRecall query, recall with rerank:    p50=%v p95=%v degraded=%v", on.p50, on.p95, on.degraded)
	broadOff, broadOn := measureLocalPair(t, plain, reranked, "broad", broad)
	t.Logf("broad query (not asserted), without rerank: p50=%v p95=%v degraded=%v", broadOff.p50, broadOff.p95, broadOff.degraded)
	t.Logf("broad query (not asserted), with rerank:    p50=%v p95=%v degraded=%v", broadOn.p50, broadOn.p95, broadOn.degraded)

	if off.p95 > recallP95Ceiling {
		t.Errorf("recall p95 without rerank %v > %v", off.p95, recallP95Ceiling)
	}
	if on.p95 > rerankP95Ceiling {
		t.Errorf("recall p95 with rerank %v > %v", on.p95, rerankP95Ceiling)
	}
	if fallbacks := on.degraded[retrieve.DegradedRerankDisabled]; float64(fallbacks) > maxRerankFallbackShare*localRerankSamples {
		t.Errorf("%d of %d recalls fell back to the fused order; the p95 is not a rerank measurement", fallbacks, localRerankSamples)
	}
}

type localSeries struct {
	p50, p95 time.Duration
	degraded map[string]int
}

// localWarmups is the number of unmeasured recalls per server before a pair of
// series: enough to fault the store's pages and the model servers' buffers in,
// so neither series pays a cold start the other does not.
const localWarmups = 20

// measureLocalPair measures the server without and with rerank on the same
// distinct queries, alternating request by request so host noise (other
// processes, GPU clocks, the OS page cache) lands on both series alike instead
// of on whichever runs first.
func measureLocalPair(t *testing.T, plain, reranked *harness, label string, query func(int) string) (localSeries, localSeries) {
	t.Helper()
	for i := 0; i < localWarmups; i++ {
		plain.recall(fmt.Sprintf("%s warm-up %d PostgreSQL", label, i))
		reranked.recall(fmt.Sprintf("%s warm-up %d PostgreSQL", label, i))
	}
	off := newLocalRecorder()
	on := newLocalRecorder()
	for i := 0; i < localRerankSamples; i++ {
		off.sample(t, plain, label+"/norerank", query(i))
		on.sample(t, reranked, label+"/rerank", query(i))
	}
	return off.series(), on.series()
}

type localRecorder struct {
	samples  []time.Duration
	degraded map[string]int
}

func newLocalRecorder() *localRecorder {
	return &localRecorder{samples: make([]time.Duration, 0, localRerankSamples), degraded: map[string]int{}}
}

// sample times one recall and records its degrade codes.
func (r *localRecorder) sample(t *testing.T, h *harness, label, q string) {
	t.Helper()
	start := time.Now()
	status, rec := h.recall(q)
	took := time.Since(start)
	if status != 200 {
		t.Fatalf("%s recall %q: status %d", label, q, status)
	}
	if len(rec.Items) == 0 {
		t.Fatalf("%s recall %q returned no items", label, q)
	}
	for _, code := range rec.Degraded {
		r.degraded[code]++
	}
	r.samples = append(r.samples, took)
}

// series orders the samples; p95 is the 95th of 100.
func (r *localRecorder) series() localSeries {
	sort.Slice(r.samples, func(i, j int) bool { return r.samples[i] < r.samples[j] })
	return localSeries{
		p50:      r.samples[len(r.samples)/2],
		p95:      r.samples[(len(r.samples)*95)/100-1],
		degraded: r.degraded,
	}
}

func localPerfHarness(t *testing.T, cfg config.Config, st *postgres.Store, a auth.Authenticator, pol policy.Policy,
	emb llm.Embedder, rr llm.Reranker) *harness {
	t.Helper()
	pv, err := policy.Version(pol)
	if err != nil {
		t.Fatalf("policy version: %v", err)
	}
	srv := httpserver.New(cfg, st, pol, pv, a, "perf-local")
	if emb != nil {
		srv.WithEmbedder(emb)
	}
	if rr != nil {
		srv.WithReranker(rr)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &harness{t: t, srv: ts, st: st, pol: pol}
}

// localReranker builds the rerank client exactly as `onemem serve` does.
func localReranker(t *testing.T, models config.Models) *modelclient.HTTPReranker {
	t.Helper()
	if !models.Rerank.Configured() {
		t.Fatal("ONEMEM_PERF_LOCAL_RERANK=1 needs ONEMEM_RERANK_BASE_URL")
	}
	return modelclient.NewReranker(models.Rerank)
}

func localEmbedder(t *testing.T, models config.Models) llm.Embedder {
	t.Helper()
	if !models.Embedding.Configured() || models.Embedding.Dim <= 0 {
		t.Fatal("ONEMEM_PERF_LOCAL_EMBED=1 needs ONEMEM_EMBEDDING_BASE_URL, _MODEL and _DIM")
	}
	client, err := modelclient.NewEmbedder(models.Embedding)
	if err != nil {
		t.Fatalf("embed client: %v", err)
	}
	return client
}

func embedderName(emb llm.Embedder) string {
	if emb == nil {
		return "none"
	}
	if qt, ok := emb.(llm.QueryTimeouter); ok {
		return fmt.Sprintf("%s (%d dims, query deadline %v)", emb.Model(), emb.Dim(), qt.QueryTimeout())
	}
	return emb.Model()
}
