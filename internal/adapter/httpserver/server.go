package httpserver

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/cache"
	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/platform/metrics"
	"github.com/huu-quyet/onemem/internal/platform/tracing"
	"github.com/huu-quyet/onemem/internal/usecase/memory"
	"github.com/huu-quyet/onemem/internal/usecase/recall"
	"github.com/huu-quyet/onemem/internal/usecase/retrieve"
)

// Server is the HTTP surface. It holds no per-request state.
type Server struct {
	cfg         config.Config
	store       Store
	policies    *policy.Resolver
	fallback    policy.Resolved
	auth        auth.Authenticator
	recall      *recall.Service
	cache       cache.Cache
	summarizer  memory.Summarizer
	extract     ExtractionQueue
	compactions *compactionJobs
	ipLimiter   *rateLimiter
	userLimiter *rateLimiter
	// trustedProxies are the peers whose X-Forwarded-For is believed when the
	// pre-auth limiter keys a request by client IP. Empty trusts no header.
	trustedProxies []*net.IPNet
	wantSchema     int
	metrics        *metrics.Metrics
	started        time.Time
	version        string
	uiSessions     *uiSessions
}

// New builds the server. Dependencies are already validated by the caller.
func New(cfg config.Config, st Store, pol policy.Policy, pv string, a auth.Authenticator, version string) *Server {
	return &Server{
		cfg:         cfg,
		store:       st,
		policies:    policy.NewResolver(pol, pv, nil, 0),
		fallback:    policy.Resolved{Policy: pol, Version: pv},
		auth:        a,
		recall:      &recall.Service{Store: st, Retriever: retrieve.Retriever{Store: st}, Location: cfg.Timezone},
		ipLimiter:   newRateLimiter(time.Now),
		userLimiter: newRateLimiter(time.Now),
		compactions: newCompactionJobs(4),
		started:     time.Now(),
		version:     version,
		uiSessions:  newUISessions(time.Now),
	}
}

// WithCache enables the recall caches over one backend. A nil cache keeps the server
// uncached, which is what tests use.
func (s *Server) WithCache(c cache.Cache) *Server {
	if c != nil {
		s.cache = c
		s.recall.Caches = recall.Caches{
			Cold:       cache.NewColdRenderer(c),
			Items:      cache.NewRetrievalCache(c),
			Embeddings: cache.NewEmbeddingCache(c),
			Semantic:   cache.NewSemanticCache(c),
		}
	}
	return s
}

// WithReranker enables the cross-encoder stage. The policy still decides whether
// it runs; without one, an enabled policy degrades to RRF order.
func (s *Server) WithReranker(r llm.Reranker) *Server {
	s.recall.Retriever.Reranker = r
	return s
}

// WithRewriter enables query rewrite. The tenant policy and its daily budget
// still decide whether a request is rewritten.
func (s *Server) WithRewriter(r *retrieve.Rewriter) *Server {
	s.recall.Rewriter = r
	return s
}

// WithEmbedder enables the semantic source. A nil embedder keeps recall
// lexical and reports degraded=no_embedding.
func (s *Server) WithEmbedder(emb llm.Embedder) *Server {
	s.recall.Retriever.Embedder = emb
	return s
}

// WithSummarizer enables hub-mode LLM compaction. Without it, and whenever the
// model fails or the budget is spent, compaction falls back to the heuristic.
func (s *Server) WithSummarizer(summ memory.Summarizer) *Server {
	s.summarizer = summ
	return s
}

// WithTenantPolicies makes the server read each tenant's policy from the
// tenant_policies table (PostgreSQL modes). The constructor's policy stays the
// fallback for tenants without a row. ttl bounds how stale a change can be.
func (s *Server) WithTenantPolicies(src policy.TenantSource, ttl time.Duration) *Server {
	s.policies = policy.NewResolver(s.fallback.Policy, s.fallback.Version, src, ttl)
	return s
}

// Policies is the resolver behind every request, for the workers that follow the
// same policies.
func (s *Server) Policies() *policy.Resolver { return s.policies }

// WithMetrics records recall latency, ingest counts and cache hits. A nil
// Metrics keeps every call site a no-op, which is the default.
func (s *Server) WithMetrics(m *metrics.Metrics) *Server {
	s.metrics = m
	s.recall.OnCacheHit = m.CacheHit
	return s
}

// WithRecallTraces stores what each recall returned and accepts feedback on it.
// The caller runs the log.
func (s *Server) WithRecallTraces(log *recall.TraceLog) *Server {
	s.recall.Traces = log
	return s
}

// WithTrustedProxies makes the pre-auth limiter key requests that arrive from
// one of these networks by the client address in X-Forwarded-For instead of
// the proxy's own address. Build the list with ParseTrustedProxies.
func (s *Server) WithTrustedProxies(nets []*net.IPNet) *Server {
	s.trustedProxies = nets
	return s
}

// WithSchemaVersion makes /readyz fail while the database is not at the
// migration version this binary expects. Zero skips the comparison (tests).
func (s *Server) WithSchemaVersion(v int) *Server {
	s.wantSchema = v
	return s
}

// Handler returns the middleware chain around the routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /readyz", s.handleReady)

	v1 := http.NewServeMux()
	v1.HandleFunc("POST /v1/events", s.requireScope("memory.write", s.handleEvents))
	v1.HandleFunc("POST /v1/memories", s.requireScope("memory.write", s.handleMemories))
	v1.HandleFunc("GET /v1/memories", s.requireScope("memory.read", s.handleListMemories))
	v1.HandleFunc("GET /v1/overview", s.requireScope("memory.read", s.handleOverview))
	v1.HandleFunc("POST /v1/recall", s.requireScope("memory.read", s.handleRecall))
	v1.HandleFunc("POST /v1/explore", s.requireScope("memory.read", s.handleExplore))
	v1.HandleFunc("GET /v1/recalls", s.requireScope("memory.read", s.handleListRecalls))
	v1.HandleFunc("GET /v1/recalls/{id}", s.requireScope("memory.read", s.handleGetRecall))
	v1.HandleFunc("POST /v1/feedback", s.requireScope("memory.write", s.handleFeedback))
	v1.HandleFunc("GET /v1/profile", s.requireScope("memory.read", s.handleGetProfile))
	v1.HandleFunc("PUT /v1/profile", s.requireScope("memory.write", s.handlePutProfile))
	v1.HandleFunc("POST /v1/forget", s.requireScope("memory.forget", s.idempotent("forget", s.handleForget)))
	v1.HandleFunc("POST /v1/compact", s.requireScope("memory.write", s.idempotent("compact", s.handleCompact)))
	v1.HandleFunc("GET /v1/compact/jobs/{id}", s.requireScope("memory.read", s.handleCompactionJob))
	v1.HandleFunc("GET /v1/sessions", s.requireScope("memory.read", s.handleSessions))
	v1.HandleFunc("GET /v1/sessions/{id}/runs", s.requireScope("memory.read", s.handleSessionRuns))
	v1.HandleFunc("GET /v1/sessions/{id}/events", s.requireScope("memory.read", s.handleSessionEvents))
	v1.HandleFunc("GET /v1/export", s.requireScope("memory.read", s.handleExport))

	v1.HandleFunc("POST /v1/skills", s.requireScope("memory.write", s.handleCreateSkill))
	v1.HandleFunc("GET /v1/skills", s.requireScope("memory.read", s.handleListSkills))
	v1.HandleFunc("GET /v1/skills/{id}", s.requireScope("memory.read", s.handleGetSkill))
	// Promotion and deprecation change what every later context window
	// injects, so they need memory.curate: a scope that federated tokens do
	// not carry by default and `onemem token create` never grants implicitly.
	// Agent and adapter credentials (memory.read/write) can only propose drafts.
	v1.HandleFunc("POST /v1/skills/{id}/promote", s.requireScope(scopeCurate, s.handlePromoteSkill))
	v1.HandleFunc("POST /v1/skills/{id}/deprecate", s.requireScope(scopeCurate, s.handleDeprecateSkill))

	v1.HandleFunc("POST /v1/procedures", s.requireScope("memory.write", s.handleCreateProcedure))
	v1.HandleFunc("GET /v1/procedures", s.requireScope("memory.read", s.handleListProcedures))
	v1.HandleFunc("GET /v1/procedures/{id}", s.requireScope("memory.read", s.handleGetProcedure))
	v1.HandleFunc("POST /v1/procedures/{id}/promote", s.requireScope(scopeCurate, s.handlePromoteProcedure))
	v1.HandleFunc("POST /v1/procedures/{id}/deprecate", s.requireScope(scopeCurate, s.handleDeprecateProcedure))

	v1.HandleFunc("POST /v1/procedure_runs", s.requireScope("memory.write", s.handleStartProcedureRun))
	v1.HandleFunc("GET /v1/procedure_runs", s.requireScope("memory.read", s.handleListProcedureRuns))
	v1.HandleFunc("POST /v1/procedure_runs/{id}/finish", s.requireScope("memory.write", s.handleFinishProcedureRun))

	v1.HandleFunc("GET /v1/habits", s.requireScope("memory.read", s.handleHabits))
	v1.HandleFunc("GET /v1/episodes", s.requireScope("memory.read", s.handleListEpisodes))
	api := s.limitIP(s.authenticate(v1))
	mux.Handle("/v1/", api)
	if s.cfg.UI {
		mux.Handle("GET /ui", http.RedirectHandler("/ui/", http.StatusTemporaryRedirect))
		mux.Handle("/ui/", s.uiHandler(api))
	}
	mux.Handle("/mcp", s.limitIP(s.authenticate(s.mcpHandler(v1))))
	if scimEnabled(s.cfg) {
		// SCIM bearer checks run per request, so the endpoints sit behind the
		// same pre-auth IP bucket as /v1 to keep token guessing rate limited.
		mux.Handle("/scim/", s.limitIP(s.scimRoutes()))
	}

	traced := tracing.Middleware(func(r *http.Request) string { return requestIDFrom(r.Context()) })
	return s.recoverer(s.requestID(s.logRequests(traced(s.guardHost(s.guardInstance(mux))))))
}

// Drain waits for the background work a 2xx/202 response already accepted: the
// traces of the last recalls, the episode rebuilds scheduled by POST /v1/events
// and the hub compactions queued by POST /v1/compact. serve calls it on shutdown, after the listener stopped,
// so accepted work still lands before the store closes.
func (s *Server) Drain(ctx context.Context) error {
	s.recall.Traces.Flush(ctx)
	if err := DrainEpisodeProjections(ctx); err != nil {
		return err
	}
	return s.compactions.Wait(ctx)
}

// ListenAndServe runs until ctx is cancelled, then lets the requests in flight
// finish within the shutdown timeout. They do not see ctx end: a write would be
// cut off half way. What still runs after the timeout is cancelled.
func (s *Server) ListenAndServe(ctx context.Context) error {
	requests, cancelRequests := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelRequests()
	srv := &http.Server{
		Addr:              s.cfg.ListenAddr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return requests },
	}

	errCh := make(chan error, 1)
	go func() {
		slog.Info("listening", "addr", s.cfg.ListenAddr, "mode", s.cfg.AuthMode, "version", s.version)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), s.cfg.ShutdownTimeout)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}
