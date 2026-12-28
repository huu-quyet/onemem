package extract

import (
	"context"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/llm"
)

// Charger is the narrow budget contract: charge tokens against a daily cap and
// report whether they fit.
type Charger interface {
	TakeBudget(ctx context.Context, scope domain.Scope, capability string, day time.Time, tokens, budget int64) (bool, error)
}

// Config is the extractor's dials. Zero values select the documented defaults;
// a Config without Chatter and Embedder is the heuristic-only mode the hub must
// stay usable in.
type Config struct {
	// Chatter enables tier 4. Nil keeps extraction at tiers 1-3.
	Chatter llm.Chatter
	// Embedder enables cosine-based dedupe and novelty. Nil falls back to text.
	Embedder llm.Embedder
	// PromptVersion is recorded on every candidate; empty uses PromptVersion.
	PromptVersion string
	// Model is recorded on every candidate so a later audit knows what wrote it.
	Model string
	// MaxTokens bounds one model answer.
	MaxTokens int
	// Timeout bounds one model call.
	Timeout time.Duration
	// DedupeThreshold, NoveltyThreshold and MinConfidence are the quality gates.
	DedupeThreshold  float64
	NoveltyThreshold float64
	MinConfidence    float64
	// Budget is the daily token cap; zero means unlimited (no charge is made).
	Budget int64
	// BudgetCapability names the budget row. Empty uses domain.CapabilityExtract.
	BudgetCapability string
	// SkipShortRetention drops turns whose privacy.retention_class is "short".
	SkipShortRetention bool
	// Location is the time zone a turn's day is taken in; nil means UTC.
	Location *time.Location
}

// Extractor runs one window through the tiers.
type Extractor struct {
	cfg Config
}

// New builds an extractor, filling defaults and never inventing a provider.
func New(cfg Config) *Extractor {
	if cfg.PromptVersion == "" {
		cfg.PromptVersion = PromptVersion
	}
	if cfg.DedupeThreshold <= 0 {
		cfg.DedupeThreshold = DefaultDedupeThreshold
	}
	if cfg.NoveltyThreshold <= 0 {
		cfg.NoveltyThreshold = DefaultNoveltyThreshold
	}
	if cfg.MinConfidence <= 0 {
		cfg.MinConfidence = DefaultMinConfidence
	}
	if cfg.BudgetCapability == "" {
		cfg.BudgetCapability = domain.CapabilityExtract
	}
	if cfg.Model == "" && cfg.Chatter != nil {
		cfg.Model = cfg.Chatter.Model()
	}
	return &Extractor{cfg: cfg}
}

// PromptVersion returns the version this extractor stamps on candidates.
func (e *Extractor) PromptVersion() string { return e.cfg.PromptVersion }

// CacheVersion is the part of a cached result's key that covers the prompt. The
// time zone decides the date the model reads beside every turn.
func (e *Extractor) CacheVersion() string {
	if e.cfg.Location == nil {
		return e.cfg.PromptVersion
	}
	// The host's own zone is always called "Local", so the offset is part of it.
	return e.cfg.PromptVersion + "@" + e.cfg.Location.String() + time.Now().In(e.cfg.Location).Format("Z07:00")
}

// Model returns the model name this extractor records.
func (e *Extractor) Model() string { return e.cfg.Model }

// HasModel reports whether tier 4 can run at all.
func (e *Extractor) HasModel() bool { return e.cfg.Chatter != nil }

// Result is one window's outcome. Degraded is non-empty when a tier could not
// run; the caller records it and continues, it never rejects the window.
type Result struct {
	Candidates    []Candidate
	Degraded      []string
	Tiers         map[string]int
	PromptVersion string
	Model         string
	InputTokens   int64
	OutputTokens  int64
	Cached        bool
}

// Extract runs the tiers in order and returns what survived. It never returns an
// error: a model outage, an exhausted budget or a malformed answer degrades the
// result to the tiers that did run.
func (e *Extractor) Extract(ctx context.Context, scope domain.Scope, w Window, known []KnownFact, charge Charger) Result {
	res := Result{
		Tiers:         map[string]int{},
		PromptVersion: e.cfg.PromptVersion,
		Model:         e.cfg.Model,
	}
	if e.cfg.SkipShortRetention {
		w = dropShortRetention(w)
	}
	if len(w.Turns) == 0 {
		return res
	}

	heuristic := RegexCandidates(w)
	for i := range heuristic {
		// Tier 1 copies its statement out of a turn, so it is grounded by
		// construction.
		heuristic[i].Grounding, heuristic[i].GroundingReason = GroundingGrounded, GroundReasonRegex
	}
	res.Tiers[TierRegex] = len(heuristic)
	e.embed(ctx, &res, heuristic, known)

	kept, dup := Dedupe(heuristic, known, e.cfg.DedupeThreshold)
	res.Tiers[TierDup] = dup
	kept, novel := Novelty(kept, known, e.cfg.NoveltyThreshold, e.cfg.MinConfidence)
	res.Tiers[TierNew] = novel

	if e.cfg.Chatter != nil {
		modelCands := e.runModel(ctx, &res, scope, w, known, charge)
		groundCandidates(modelCands, w)
		// Before the dedupe below, which would drop the dated statement as a
		// restatement of the undated one.
		kept = dropUndated(kept, modelCands, e.cfg.MinConfidence)
		if len(modelCands) > 0 {
			e.embed(ctx, &res, modelCands, nil)
			// Compare against the heuristic survivors too: the model restating
			// tier 1 output is the most common duplicate.
			combined := make([]KnownFact, 0, len(known)+len(kept))
			combined = append(combined, known...)
			for _, c := range kept {
				combined = append(combined, KnownFact{Kind: c.Kind, Statement: c.Statement, Vector: c.Vector})
			}
			modelCands, _ = Dedupe(modelCands, combined, e.cfg.DedupeThreshold)
			modelCands, _ = Novelty(modelCands, combined, e.cfg.NoveltyThreshold, e.cfg.MinConfidence)
			res.Tiers[TierModel] = len(modelCands)
			kept = append(kept, modelCands...)
		}
	}
	if len(kept) > 20 {
		kept = kept[:20]
	}
	res.Candidates = kept
	return res
}

// runModel renders, charges and calls tier 4, recording why it was skipped.
func (e *Extractor) runModel(ctx context.Context, res *Result, scope domain.Scope, w Window, known []KnownFact, charge Charger) []Candidate {
	rendered, err := renderWindow(w, known, e.cfg.Location)
	if err != nil {
		res.Degraded = append(res.Degraded, DegradedPrompt)
		return nil
	}
	prompt := rendered.prompt
	if charge != nil && e.cfg.Budget > 0 {
		want := estimateTokens(systemPrompt, prompt)
		ok, err := charge.TakeBudget(ctx, scope, e.cfg.BudgetCapability, time.Now().UTC(), want, e.cfg.Budget)
		switch {
		case err != nil:
			res.Degraded = append(res.Degraded, DegradedBudgetStore)
			return nil
		case !ok:
			res.Degraded = append(res.Degraded, llm.CodeBudgetExhausted)
			return nil
		}
	}
	cands, resp, degraded, err := e.callModel(ctx, prompt, rendered.eventIDs, allowedIDs(w), w.EventIDs())
	res.Degraded = append(res.Degraded, degraded...)
	res.InputTokens += int64(resp.InputTokens)
	res.OutputTokens += int64(resp.OutputTokens)
	if err != nil {
		return nil
	}
	return cands
}

// embed fills candidate vectors when an embedder exists. A failure is recorded
// and the tiers continue with text comparison: dedupe quality degrades, the
// window does not fail.
func (e *Extractor) embed(ctx context.Context, res *Result, cands []Candidate, known []KnownFact) {
	if e.cfg.Embedder == nil || len(cands) == 0 {
		return
	}
	texts := make([]string, 0, len(cands)+len(known))
	for _, c := range cands {
		texts = append(texts, c.Statement)
	}
	vecs, err := e.cfg.Embedder.Embed(ctx, llm.KindDocument, texts)
	if err != nil || len(vecs) != len(texts) {
		res.Degraded = append(res.Degraded, DegradedEmbeddingUnavailable)
		return
	}
	for i := range cands {
		cands[i].Vector = vecs[i]
	}
}

func allowedIDs(w Window) map[string]struct{} {
	out := make(map[string]struct{}, len(w.Turns))
	for _, t := range w.Turns {
		out[t.EventID] = struct{}{}
	}
	return out
}

func dropShortRetention(w Window) Window {
	kept := make([]Turn, 0, len(w.Turns))
	for _, t := range w.Turns {
		if t.RetentionClass == "short" {
			continue
		}
		kept = append(kept, t)
	}
	if len(kept) == len(w.Turns) {
		return w
	}
	w.Turns = kept
	if len(kept) == 0 {
		w.Start, w.End = time.Time{}, time.Time{}
	} else {
		w.Start, w.End = kept[0].Ts, kept[len(kept)-1].Ts
	}
	return w
}
