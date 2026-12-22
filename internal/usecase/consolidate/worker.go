package consolidate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/platform/tracing"
	"github.com/huu-quyet/onemem/internal/usecase/extract"
)

// Store is the persistence the worker needs. Narrowing it keeps the
// worker testable without a database and documents exactly what it touches.
type Store interface {
	ClaimJobs(ctx context.Context, owner, kind string, limit int, lease time.Duration) ([]domain.JobClaim, error)
	Job(ctx context.Context, s domain.Scope, jobID string) (domain.Job, error)
	EventsBySession(ctx context.Context, s domain.Scope, sessionID string) ([]event.Event, error)
	ListFacts(ctx context.Context, s domain.Scope) ([]domain.FactHit, error)
	InsertCandidate(ctx context.Context, s domain.Scope, in domain.CandidateInput) (bool, error)
	Candidates(ctx context.Context, s domain.Scope, status string, limit int) ([]domain.Candidate, error)
	AcceptCandidate(ctx context.Context, s domain.Scope, id string, in domain.FactInput) (domain.ConsolidationResult, error)
	FinishJob(ctx context.Context, s domain.Scope, jobID, status string, stats map[string]any, jobErr string) error
	RetryJob(ctx context.Context, s domain.Scope, jobID string, notBefore time.Time, stats map[string]any, jobErr string) error
	DecayFacts(ctx context.Context, s domain.Scope, d domain.FactDecay, limit int) (int, error)
	TakeBudget(ctx context.Context, s domain.Scope, capability string, day time.Time, tokens, budget int64) (bool, error)
	Epochs(ctx context.Context, s domain.Scope) (cold, hot int64, err error)
}

// ResultCache reuses one extraction result while the user's hot epoch is
// unchanged. Fetch runs fn on a miss and reports whether the payload was reused.
type ResultCache interface {
	Fetch(ctx context.Context, key string, epochHot int64, fn func(context.Context) ([]byte, error)) (payload []byte, hit bool, err error)
}

// Config is the worker's dials.
type Config struct {
	// Owner is the lease owner recorded on every claim. Empty uses "serve".
	Owner string
	// Kind is the job kind to claim. Empty uses "extract".
	Kind string
	// Lease bounds how long a claim is exclusive.
	Lease time.Duration
	// Batch is how many jobs one step claims.
	Batch int
	// Interval is the idle poll period.
	Interval time.Duration
	// Rules decide auto-accept.
	Rules Rules
	// Cache is C4. Nil disables result reuse.
	Cache ResultCache
	// Logger receives warnings. Nil uses slog.Default().
	Logger *slog.Logger
	// MaxAttempts caps how many times a failing job is tried. Zero uses
	// domain.MaxJobAttempts, which is also the cap the claim enforces on a lease
	// that expired without an outcome.
	MaxAttempts int
	// RetryBase is the first retry delay; each further attempt doubles it.
	// Zero uses 30s.
	RetryBase time.Duration
	// RetryMax caps one retry delay. Zero uses 10m.
	RetryMax time.Duration
	// DecayHalfLife is the confidence half-life of live facts (see
	// domain.FactDecay). Zero uses 180 days; a negative value disables decay.
	DecayHalfLife time.Duration
	// DecayFloor is the confidence decay never goes below. Zero uses 0.2.
	DecayFloor float64
	// DecayStep is the minimum time between two decay steps of one fact. Zero
	// uses 24h.
	DecayStep time.Duration
}

// Defaults for the retry and decay dials.
const (
	DefaultRetryBase     = 30 * time.Second
	DefaultRetryMax      = 10 * time.Minute
	DefaultDecayHalfLife = 180 * 24 * time.Hour
	DefaultDecayFloor    = 0.2
	DefaultDecayStep     = 24 * time.Hour
)

// Worker claims extraction jobs and writes candidates. It never blocks a turn:
// a turn only enqueues, and every failure is recorded on the job.
type Worker struct {
	st  Store
	ex  *extract.Extractor
	cfg Config
	log *slog.Logger
}

// New builds a worker. ex may be heuristic-only.
func New(st Store, ex *extract.Extractor, cfg Config) *Worker {
	if cfg.Owner == "" {
		cfg.Owner = "serve"
	}
	if cfg.Kind == "" {
		cfg.Kind = "extract"
	}
	if cfg.Lease <= 0 {
		cfg.Lease = 2 * time.Minute
	}
	if cfg.Batch <= 0 {
		cfg.Batch = 4
	}
	if cfg.Interval <= 0 {
		cfg.Interval = 2 * time.Second
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = domain.MaxJobAttempts
	}
	if cfg.RetryBase <= 0 {
		cfg.RetryBase = DefaultRetryBase
	}
	if cfg.RetryMax <= 0 {
		cfg.RetryMax = DefaultRetryMax
	}
	if cfg.DecayHalfLife == 0 {
		cfg.DecayHalfLife = DefaultDecayHalfLife
	}
	if cfg.DecayFloor <= 0 {
		cfg.DecayFloor = DefaultDecayFloor
	}
	if cfg.DecayStep <= 0 {
		cfg.DecayStep = DefaultDecayStep
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Worker{st: st, ex: ex, cfg: cfg, log: logger}
}

// Rules returns the rules the worker applies.
func (w *Worker) Rules() Rules { return w.cfg.Rules }

// Run polls until ctx is cancelled. A failing step is logged, not fatal: one bad
// window must not stop the rest.
func (w *Worker) Run(ctx context.Context) {
	ticker := time.NewTicker(w.cfg.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := w.Step(ctx); err != nil {
				if errors.Is(err, context.Canceled) {
					return
				}
				w.log.Warn("extract worker step failed", "err", err)
			}
		}
	}
}

// Step claims one batch and processes it, returning how many jobs finished.
func (w *Worker) Step(ctx context.Context) (int, error) {
	claims, err := w.st.ClaimJobs(ctx, w.cfg.Owner, w.cfg.Kind, w.cfg.Batch, w.cfg.Lease)
	if err != nil {
		return 0, fmt.Errorf("consolidate: claim: %w", err)
	}
	done := 0
	var firstErr error
	for _, claim := range claims {
		if err := w.processClaim(ctx, claim); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		done++
	}
	return done, firstErr
}

// Stats is what one processed window reports. It is stored on the job and shown
// by `onemem stats`.
type Stats struct {
	Turns      int            `json:"turns"`
	Candidates int            `json:"candidates"`
	Created    int            `json:"created"`
	Accepted   int            `json:"accepted"`
	Held       int            `json:"held"`
	Rejected   int            `json:"rejected"`
	Cached     int            `json:"cached,omitempty"`
	Tiers      map[string]int `json:"tiers,omitempty"`
	Degraded   []string       `json:"degraded,omitempty"`
}

// processClaim recovers the window and writes it, recording the outcome on the
// job either way.
func (w *Worker) processClaim(ctx context.Context, claim domain.JobClaim) error {
	ctx, span := tracing.Start(ctx, "extract.job", tracing.Str(tracing.KeyJobID, claim.JobID))
	defer span.End()
	scope := domain.Scope{TenantID: claim.TenantID, UserID: claim.UserID}
	job, err := w.st.Job(ctx, scope, claim.JobID)
	if err != nil {
		return fmt.Errorf("consolidate: read job %s: %w", claim.JobID, err)
	}
	stats, err := w.Extract(ctx, scope, job)
	tracing.SetAttributes(span, tracing.Int(tracing.KeyItems, stats.Candidates), tracing.Int(tracing.KeyEvents, stats.Turns))
	if err != nil {
		if ctx.Err() != nil {
			// Shutdown, not a job fault: the lease expires and the next claim
			// picks the job up again without spending a retry on it here.
			return err
		}
		if notBefore, ok := w.retryAt(job, err, time.Now()); ok {
			tracing.SetAttributes(span, tracing.Str(tracing.KeyOutcome, "retry"))
			w.retryJob(ctx, scope, claim.JobID, notBefore, stats, err)
			return err
		}
		tracing.SetAttributes(span, tracing.Str(tracing.KeyOutcome, "failed"))
		w.finishJob(ctx, scope, claim.JobID, "failed", stats, err)
		return err
	}
	tracing.SetAttributes(span, tracing.Str(tracing.KeyOutcome, "done"))
	w.finishJob(ctx, scope, claim.JobID, "done", stats, nil)
	w.decay(ctx, scope)
	return nil
}

// Extract runs one job's window and applies the rules. It is exported so the
// `onemem extract` command can run a window synchronously.
func (w *Worker) Extract(ctx context.Context, scope domain.Scope, job domain.Job) (Stats, error) {
	stats := Stats{Tiers: map[string]int{}}
	if job.SessionID == "" {
		return stats, fmt.Errorf("%w: job has no session", errPermanent)
	}
	events, err := w.st.EventsBySession(ctx, scope, job.SessionID)
	if err != nil {
		return stats, fmt.Errorf("consolidate: read session %s: %w", job.SessionID, err)
	}
	turns := windowTurns(events, job)
	if len(turns) == 0 {
		return stats, nil
	}
	stats.Turns = len(turns)

	// Every window of the job is extracted, not only the last one: a job widened
	// by a re-enqueue, or a follow-up promoted after a busy job, covers turns
	// that no earlier job saw. Windows are cut from the job's own turns, so a
	// retried job produces the same windows and hits the same C4 entries.
	windows := extract.Windows(turns)
	if len(windows) == 0 {
		return stats, nil
	}
	known, err := w.knownFacts(ctx, scope)
	if err != nil {
		return stats, err
	}
	keys := make(map[string]struct{})
	for _, window := range windows {
		if err := w.extractWindow(ctx, scope, window, known, keys, &stats); err != nil {
			return stats, err
		}
	}
	accepted, held, rejected, err := w.applyRules(ctx, scope, keys)
	stats.Accepted, stats.Held = accepted, held
	stats.Rejected += rejected
	if err != nil {
		return stats, err
	}
	return stats, nil
}

// extractWindow runs the tiers over one window and stores its candidates,
// adding their dedupe keys to keys and their counts to stats.
func (w *Worker) extractWindow(ctx context.Context, scope domain.Scope, window extract.Window, known []extract.KnownFact, keys map[string]struct{}, stats *Stats) error {
	res, err := w.extract(ctx, scope, window, known)
	if err != nil {
		return err
	}
	stats.Candidates += len(res.Candidates)
	for tier, n := range res.Tiers {
		stats.Tiers[tier] += n
	}
	for _, d := range res.Degraded {
		if !containsString(stats.Degraded, d) {
			stats.Degraded = append(stats.Degraded, d)
		}
	}
	if res.Cached {
		stats.Cached++
	}
	for _, c := range res.Candidates {
		payload, err := EncodePayload(c)
		if err != nil {
			return fmt.Errorf("consolidate: encode candidate: %w", err)
		}
		created, err := w.st.InsertCandidate(ctx, scope, domain.CandidateInput{
			SessionID:      window.SessionID,
			Kind:           c.Kind,
			Payload:        payload,
			Confidence:     c.Confidence,
			DedupeKey:      c.DedupeKey,
			PromptVersion:  res.PromptVersion,
			Model:          res.Model,
			SourceEventIDs: c.SourceEventIDs,
		})
		if errors.Is(err, domain.ErrForgottenSource) {
			// The user forgot a source turn after the window was read: the
			// proposal is dropped, which is the outcome the forget asked for.
			stats.Rejected++
			continue
		}
		if err != nil {
			return fmt.Errorf("consolidate: insert candidate: %w", err)
		}
		if created {
			stats.Created++
		}
		keys[c.DedupeKey] = struct{}{}
	}
	return nil
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// extract runs the tiers, reusing a stored result for the same content, model
// and prompt version. The payload is cached under the hot epoch because the
// dedupe and novelty tiers depend on the live fact set: an entry written before
// a fact was accepted or forgotten must read as a miss.
func (w *Worker) extract(ctx context.Context, scope domain.Scope, window extract.Window, known []extract.KnownFact) (extract.Result, error) {
	if w.cfg.Cache == nil {
		return w.ex.Extract(ctx, scope, window, known, w.st), nil
	}
	_, hot, err := w.st.Epochs(ctx, scope)
	if err != nil {
		// A cache that cannot be stamped is still a cache; fall through rather
		// than fail an extraction the model could have produced.
		w.log.Warn("extract cache epoch unavailable", "error", err)
		return w.ex.Extract(ctx, scope, window, known, w.st), nil
	}
	key := domain.ExtractionCacheKey(scope, w.ex.Model(), w.ex.PromptVersion(), contentHash(window))
	payload, hit, err := w.cfg.Cache.Fetch(ctx, key, hot, func(ctx context.Context) ([]byte, error) {
		res := w.ex.Extract(ctx, scope, window, known, w.st)
		return json.Marshal(res)
	})
	if err != nil {
		w.log.Warn("extract cache read failed", "error", err)
		return w.ex.Extract(ctx, scope, window, known, w.st), nil
	}
	var res extract.Result
	if err := json.Unmarshal(payload, &res); err != nil {
		w.log.Warn("extract cache payload invalid", "error", err)
		return w.ex.Extract(ctx, scope, window, known, w.st), nil
	}
	res.Cached = hit
	return res, nil
}

// contentHash is the C4 key's content segment: the exact window text.
func contentHash(w extract.Window) string {
	sum := sha256.Sum256([]byte(w.Text()))
	return hex.EncodeToString(sum[:])
}

// applyRules accepts the pending candidates this window produced that the rules
// allow. Matching by dedupe key makes a retried window converge: the second run
// finds the same pending candidates and does not write a second fact.
func (w *Worker) applyRules(ctx context.Context, scope domain.Scope, keys map[string]struct{}) (accepted, held, rejected int, err error) {
	if len(keys) == 0 {
		return 0, 0, 0, nil
	}
	pending, err := w.st.Candidates(ctx, scope, "pending", 200)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("consolidate: list pending: %w", err)
	}
	for _, c := range pending {
		if _, ok := keys[c.DedupeKey]; !ok {
			continue
		}
		action, _ := w.cfg.Rules.Decide(c)
		if action != ActionAccept {
			held++
			continue
		}
		if _, err := AcceptWithRate(ctx, w.st, scope, c, w.cfg.Rules.ReinforceRate); err != nil {
			if errors.Is(err, domain.ErrForgottenSource) || errors.Is(err, domain.ErrBadCandidateState) {
				rejected++
				continue
			}
			return accepted, held, rejected, err
		}
		accepted++
	}
	return accepted, held, rejected, nil
}

// Accept applies one candidate as a fact. It is the single path used by the
// worker, the CLI approve command and the review loop, so the mapping from a
// proposal to a fact exists once.
func Accept(ctx context.Context, st Store, scope domain.Scope, c domain.Candidate) (domain.ConsolidationResult, error) {
	return AcceptWithRate(ctx, st, scope, c, 0)
}

// AcceptWithRate is Accept with the policy's reinforcement rate.
func AcceptWithRate(ctx context.Context, st Store, scope domain.Scope, c domain.Candidate, rate float64) (domain.ConsolidationResult, error) {
	fact, err := Fact(c, time.Now().UTC())
	if err != nil {
		return domain.ConsolidationResult{}, err
	}
	fact.ReinforceRate = rate
	return st.AcceptCandidate(ctx, scope, c.ID, fact)
}

// knownFacts loads the live facts a window is compared against. The list is
// capped because dedupe is linear: a user with a huge journal pays for the
// newest facts only, which is where a restatement would appear.
func (w *Worker) knownFacts(ctx context.Context, scope domain.Scope) ([]extract.KnownFact, error) {
	hits, err := w.st.ListFacts(ctx, scope)
	if err != nil {
		return nil, fmt.Errorf("consolidate: list facts: %w", err)
	}
	const maxKnown = 200
	out := make([]extract.KnownFact, 0, min(len(hits), maxKnown))
	for _, h := range hits {
		if len(out) >= maxKnown {
			break
		}
		out = append(out, extract.KnownFact{
			ID:        h.ID,
			Kind:      candidateKindFor(h.Kind),
			Statement: h.Statement,
			Vector:    h.Vector,
		})
	}
	return out, nil
}

// candidateKindFor maps a stored fact kind back onto the extractor vocabulary so
// the tiers compare like with like.
func candidateKindFor(kind string) string {
	switch kind {
	case "fact":
		return extract.KindFact
	case "preference":
		return extract.KindProfile
	case "event":
		return extract.KindDecision
	default:
		return kind
	}
}

// windowTurns keeps the turns that fall inside the job's window. A job with no
// bounds (the session_start case) sees the whole session.
func windowTurns(events []event.Event, job domain.Job) []extract.Turn {
	turns := extract.FromEvents(events)
	if job.WindowStart.IsZero() && job.WindowEnd.IsZero() {
		return turns
	}
	out := make([]extract.Turn, 0, len(turns))
	for _, t := range turns {
		if !job.WindowStart.IsZero() && t.Ts.Before(job.WindowStart) {
			continue
		}
		if !job.WindowEnd.IsZero() && t.Ts.After(job.WindowEnd) {
			continue
		}
		out = append(out, t)
	}
	return out
}

func (w *Worker) finishJob(ctx context.Context, scope domain.Scope, jobID, status string, stats Stats, cause error) {
	if err := w.st.FinishJob(ctx, scope, jobID, status, statsPayload(stats), errText(cause)); err != nil {
		w.log.Warn("finish job failed", "job", jobID, "err", err)
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func statsPayload(stats Stats) map[string]any {
	return map[string]any{
		"turns":      stats.Turns,
		"candidates": stats.Candidates,
		"created":    stats.Created,
		"accepted":   stats.Accepted,
		"held":       stats.Held,
		"rejected":   stats.Rejected,
		"cached":     stats.Cached,
		"tiers":      stats.Tiers,
		"degraded":   stats.Degraded,
	}
}
