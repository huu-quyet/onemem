// Package app is the composition root: it is the only place that chooses which
// adapter stands behind each port and starts the background workers.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/cache"
	"github.com/huu-quyet/onemem/internal/adapter/httpserver"
	"github.com/huu-quyet/onemem/internal/adapter/modelclient"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/adapter/postgres/migrate"
	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/platform/metrics"
	"github.com/huu-quyet/onemem/internal/platform/tracing"
	"github.com/huu-quyet/onemem/internal/platform/version"
	"github.com/huu-quyet/onemem/internal/usecase/consolidate"
	"github.com/huu-quyet/onemem/internal/usecase/embedding"
	"github.com/huu-quyet/onemem/internal/usecase/memory"
	"github.com/huu-quyet/onemem/internal/usecase/recall"
	"github.com/huu-quyet/onemem/internal/usecase/retrieve"
)

// Options is what the operator chose on the command line, already resolved.
type Options struct {
	Config        config.Config
	Models        config.Models
	Policy        policy.Policy
	PolicyVersion string
	// PurgeInterval is how often short-retention rows older than
	// RetentionWindow are redacted; zero leaves it to `onemem purge`.
	PurgeInterval   time.Duration
	RetentionWindow time.Duration
}

// server carries the pieces while serve wires them.
type server struct {
	Options
	store    *postgres.Store
	metrics  *metrics.Metrics
	cache    cache.Cache
	http     *httpserver.Server
	embedder llm.Embedder
	chatter  llm.Chatter
}

// Serve runs the HTTP server and its workers until ctx ends, then drains the
// background work it already accepted.
func Serve(ctx context.Context, opt Options) error {
	cfg := opt.Config
	// Tracing is off unless ONEMEM_OTLP_ENDPOINT is set. Spans carry ids,
	// lengths and degraded codes only; see internal/platform/tracing.
	flushTraces, err := tracing.Setup(ctx, cfg.OTLPEndpoint, version.Version)
	if err != nil {
		return err
	}
	if cfg.OTLPEndpoint != "" {
		// The URL may carry credentials.
		if u, err := url.Parse(cfg.OTLPEndpoint); err == nil {
			slog.Info("tracing enabled", "endpoint_host", u.Host)
		}
	}
	defer func() {
		fctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := flushTraces(fctx); err != nil {
			slog.Warn("trace flush failed", "err", err)
		}
	}()

	s := &server{Options: opt}
	s.startMetrics(ctx)

	st, authn, err := openBackend(ctx, cfg)
	if err != nil {
		return err
	}
	defer st.Close()
	s.store = st
	if err := checkServingLogin(ctx, cfg, st); err != nil {
		return err
	}
	// The serve lock makes `embed init` refuse to run DDL under a live server
	// that cached the old vector width.
	lock, err := postgres.AcquireServeLock(ctx, cfg.DBURL)
	if err != nil {
		return err
	}
	defer lock.Close()
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	go func() {
		if err := lock.Watch(ctx, 10*time.Second); err != nil {
			stop(err)
		}
	}()

	if s.cache, err = cache.New(cfg.CacheDriver, cfg.CacheDir); err != nil {
		return err
	}
	defer s.cache.Close()
	instance, err := st.InstanceID(ctx)
	if err != nil {
		return err
	}
	s.cache = cache.Namespace(s.cache, instance)
	slog.Info("cache", "driver", s.cache.Stats().Driver)

	proxies, err := httpserver.ParseTrustedProxies(cfg.TrustedProxies)
	if err != nil {
		return fmt.Errorf("ONEMEM_TRUSTED_PROXIES: %w", err)
	}
	// The policy file is only the fallback: each tenant keeps its own policy in
	// the database.
	s.http = httpserver.New(cfg, st, opt.Policy, opt.PolicyVersion, authn, version.Version).
		WithCache(s.cache).WithSchemaVersion(migrate.Latest()).WithMetrics(s.metrics).
		WithTrustedProxies(proxies).WithTenantPolicies(st, policy.DefaultResolverTTL)

	if keep := cfg.RecallTraceRetention; keep > 0 {
		traces := recall.NewTraceLog(st, keep, s.metrics.TracesDropped)
		s.http.WithRecallTraces(traces)
		background(ctx, "recall trace writer", traces.Run)
	}
	if err := s.startVectorIndex(ctx, instance); err != nil {
		return err
	}
	if err := s.wireModels(ctx); err != nil {
		return err
	}
	s.startExtraction(ctx)
	s.startRetention(ctx)

	serveErr := s.http.ListenAndServe(ctx)
	// Work accepted by a 2xx response finishes before the store closes: episode
	// rebuilds after ingest, compactions after a 202.
	drainCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	if err := s.http.Drain(drainCtx); err != nil {
		slog.Warn("background work not drained", "err", err)
	}
	if errors.Is(context.Cause(ctx), postgres.ErrServeLockLost) {
		return context.Cause(ctx)
	}
	return serveErr
}

// checkServingLogin refuses a database login that could bypass row security.
// Embedded mode has one local tenant and accepts an owner login.
func checkServingLogin(ctx context.Context, cfg config.Config, st *postgres.Store) error {
	if cfg.AuthMode == config.ModeEmbedded {
		return nil
	}
	if admin := os.Getenv("ONEMEM_ADMIN_DB_URL"); admin != "" && admin == cfg.DBURL {
		return errors.New("serve must not use ONEMEM_ADMIN_DB_URL; set ONEMEM_DB_URL to a login that is only a member of onemem_app and onemem_readonly")
	}
	return postgres.CheckServingRole(ctx, st)
}

// startMetrics leaves s.metrics nil unless ONEMEM_METRICS_ADDR is set; a nil
// *Metrics is a no-op everywhere it is threaded.
func (s *server) startMetrics(ctx context.Context) {
	addr := s.Config.MetricsAddr
	if addr == "" {
		return
	}
	s.metrics = metrics.New()
	go func() {
		if err := s.metrics.Serve(ctx, addr); err != nil && ctx.Err() == nil {
			slog.Warn("metrics listener stopped", "err", err)
		}
	}()
}

// wireModels connects the configured model endpoints. Every one is optional:
// recall and compaction degrade with a code instead of failing without it.
func (s *server) wireModels(ctx context.Context) error {
	if e := s.Models.Embedding; e.Configured() {
		client, err := modelclient.NewEmbedder(e)
		if err != nil {
			return err
		}
		s.embedder = s.metrics.WrapEmbedder(client)
		s.http.WithEmbedder(s.embedder)
		background(ctx, "embedding worker", embedding.New(s.store, s.embedder, 64).Run)
		// Skills and procedures carry their own vectors; without this worker
		// they would never be found by meaning.
		background(ctx, "registry embedding worker", embedding.NewRegistry(s.store, s.embedder, 64).Run)
		slog.Info("embedding configured", "model", client.Model(), "dim", client.Dim())
	}
	// Policy retrieval.rerank decides whether a recall pays for it.
	if e := s.Models.Rerank; e.Configured() {
		client := modelclient.NewReranker(e)
		s.http.WithReranker(s.metrics.WrapReranker(client))
		slog.Info("rerank configured", "model", client.Model())
	}
	if e := s.Models.LLM; e.Configured() {
		client, err := modelclient.NewChat(e)
		if err != nil {
			return err
		}
		s.chatter = s.metrics.WrapChatter(client)
		s.http.WithSummarizer(&memory.LLM{
			Chatter:        s.chatter,
			PromptVersion:  memory.SummaryPromptVersion,
			MaxInputTokens: e.MaxInputTokens,
			MaxTokens:      e.MaxTokens,
			Budget:         s.store,
		})
		// Policy retrieval.rewrite holds the switch and the budget.
		s.http.WithRewriter(retrieve.NewRewriter(s.chatter))
		slog.Info("llm configured", "model", client.Model())
	}
	return nil
}

// startExtraction runs the extraction worker when it is enabled and a chat model
// exists: without one the hub would only queue work it cannot drain. `onemem
// extract` runs the heuristic tiers by hand.
func (s *server) startExtraction(ctx context.Context) {
	if !s.Config.ExtractEnabled {
		return
	}
	if s.chatter == nil {
		slog.Info("extract worker not started: ONEMEM_LLM_BASE_URL is not set")
		return
	}
	ex := NewExtractor(s.Policy, s.chatter, s.embedder, s.Config.Timezone)
	s.http.WithExtractionQueue(consolidate.NewQueue(s.store))
	worker := consolidate.New(s.store, ex, consolidate.Config{
		Settings: extractSettings(s.http.Policies(), s.chatter, s.embedder, s.Config.Timezone),
		Cache:    cache.NewExtractionCache(s.cache),
	})
	go worker.Run(ctx)
	if s.metrics != nil {
		go runBacklogGauge(ctx, s.metrics, s.store, 30*time.Second)
	}
	slog.Info("extract worker started", "model", ex.Model(), "prompt_version", ex.PromptVersion())
}

func (s *server) startRetention(ctx context.Context) {
	if s.PurgeInterval <= 0 {
		return
	}
	background(ctx, "retention purge", func(ctx context.Context) error {
		return memory.RunPurge(ctx, s.PurgeInterval, memory.RetentionConfig{
			Store: s.store, OlderThan: s.RetentionWindow, Batch: 1000, Log: slog.Default(),
		})
	})
	slog.Info("retention purge started", "interval", s.PurgeInterval, "window", s.RetentionWindow)
}

// background runs fn until ctx ends and logs an early stop.
func background(ctx context.Context, name string, fn func(context.Context) error) {
	go func() {
		if err := fn(ctx); err != nil && ctx.Err() == nil {
			slog.Warn(name+" stopped", "err", err)
		}
	}()
}

// runBacklogGauge refreshes onemem_extract_backlog until ctx ends. A failed read
// keeps the previous value and logs once per failure streak, not per tick.
func runBacklogGauge(ctx context.Context, m *metrics.Metrics, src interface {
	ExtractBacklog(context.Context) (int64, error)
}, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	failing := false
	for {
		n, err := src.ExtractBacklog(ctx)
		switch {
		case err == nil:
			m.SetExtractBacklog(int(n))
			failing = false
		case ctx.Err() == nil && !failing:
			slog.Warn("extract backlog read failed", "err", err)
			failing = true
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
