// Package policy owns the memory policy plane (onemem.json / tenant_policies).
package policy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
)

// Policy mirrors the onemem.json schema version 1.
type Policy struct {
	SchemaVersion int    `json:"schema_version"`
	Project       string `json:"project"`

	Storage Storage `json:"storage"`
	Context Context `json:"context"`

	Compaction Compaction `json:"compaction"`
	Retrieval  Retrieval  `json:"retrieval"`
	Capture    Capture    `json:"capture"`
	// Models is nil unless a policy opts into model budgets, so the original hash of
	// an untouched policy is unchanged.
	Models *Models `json:"models,omitempty"`
	// RateLimit is nil unless a tenant overrides the process request limits.
	// The pointer plus omitempty keeps the original hash unchanged.
	RateLimit *RateLimit `json:"rate_limit,omitempty"`
	// Extract is nil unless a tenant tunes extraction or consolidation. The
	// pointer plus omitempty keeps the original hash unchanged.
	Extract *ExtractPolicy `json:"extract,omitempty"`
	// Registry is nil unless a tenant tunes skill and procedure activation. The
	// pointer plus omitempty keeps the original hash unchanged.
	Registry *RegistryPolicy `json:"registry,omitempty"`
}

// RegistryPolicy tunes how procedures leave shadow. Activation always needs an
// explicit confirmation flag; this section only sets the evidence floor.
type RegistryPolicy struct {
	// PromoteMinRuns is the number of recorded shadow runs a procedure needs
	// before it may become active. Zero or unset falls back to the default.
	PromoteMinRuns *int `json:"promote_min_runs,omitempty"`
	// PromoteMinRate is the share of successful shadow runs required.
	PromoteMinRate *float64 `json:"promote_min_rate,omitempty"`
	// PromoteMinUsers is the number of different users who must have run a shared
	// procedure with success. It does not apply to a procedure of one user.
	PromoteMinUsers *int `json:"promote_min_users,omitempty"`
	// MaxSkills caps how many skill metadata lines are injected per turn.
	MaxSkills *int `json:"max_skills,omitempty"`
}

// Registry defaults: how often a procedure must succeed before it is promoted.
const (
	DefaultPromoteMinRuns = 3
	DefaultPromoteMinRate = 0.6
	// One user must not be able to carry a procedure to everybody else.
	DefaultPromoteMinUsers = 3
	DefaultMaxSkills       = 2
)

// PromoteGate returns the evidence floor a procedure must clear before it may
// be activated.
func (p Policy) PromoteGate() domain.PromoteGate {
	gate := domain.PromoteGate{MinRuns: DefaultPromoteMinRuns, MinRate: DefaultPromoteMinRate, MinUsers: DefaultPromoteMinUsers}
	if p.Registry == nil {
		return gate
	}
	if p.Registry.PromoteMinRuns != nil {
		gate.MinRuns = *p.Registry.PromoteMinRuns
	}
	if p.Registry.PromoteMinRate != nil {
		gate.MinRate = *p.Registry.PromoteMinRate
	}
	if p.Registry.PromoteMinUsers != nil {
		gate.MinUsers = *p.Registry.PromoteMinUsers
	}
	return gate
}

// SkillMetadataLimit returns how many skill metadata lines may be injected.
func (p Policy) SkillMetadataLimit() int {
	limit := DefaultMaxSkills
	if p.Registry != nil && p.Registry.MaxSkills != nil {
		limit = *p.Registry.MaxSkills
	}
	if limit < 0 {
		limit = 0
	}
	if limit > DefaultMaxSkills {
		limit = DefaultMaxSkills
	}
	return limit
}

// ExtractPolicy tunes the extraction and consolidation stages. Every field is a
// pointer so a policy that names only one knob leaves the rest at their
// documented defaults.
type ExtractPolicy struct {
	// BudgetTokensPerDay caps what one user's extraction may spend on a day.
	// Zero or unset means unlimited.
	BudgetTokensPerDay *int64 `json:"budget_tokens_per_day,omitempty"`
	// AutoAccept applies candidates that clear MinConfidence without review.
	AutoAccept *bool `json:"auto_accept,omitempty"`
	// MinConfidence is the confidence floor for auto-accept.
	MinConfidence *float64 `json:"min_confidence,omitempty"`
	// NoveltyThreshold suppresses a candidate that is near-identical to a known
	// fact (cosine similarity at or above it).
	NoveltyThreshold *float64 `json:"novelty_threshold,omitempty"`
	// DedupeThreshold is the cosine similarity at which two candidates in one
	// window are treated as the same statement.
	DedupeThreshold *float64 `json:"dedupe_threshold,omitempty"`
	// ReinforceRate is the share of remaining doubt one new confirmation of a
	// live fact removes (0 < rate <= 1, default 0.15).
	ReinforceRate *float64 `json:"reinforce_rate,omitempty"`
}

// What an unset extract field means. Extraction uses them, and a project policy
// is narrowed against them.
const (
	DefaultAutoAcceptConfidence = 0.9
	DefaultDedupeThreshold      = 0.92
	DefaultNoveltyThreshold     = 0.80
)

type Storage struct {
	Dir    string `json:"dir"`
	Export Export `json:"export"`
}

type Export struct {
	Enabled bool   `json:"enabled"`
	Format  string `json:"format"`
}

type Context struct {
	ModelWindowTokens    int            `json:"model_window_tokens"`
	ReservedOutputTokens int            `json:"reserved_output_tokens"`
	MaxInputTokens       int            `json:"max_input_tokens"`
	RecallBudgetTokens   int            `json:"recall_budget_tokens"`
	HistoryKeepTokens    int            `json:"history_keep_tokens"`
	BlockBudgetPct       map[string]int `json:"block_budget_pct"`
}

type Compaction struct {
	Mode             string `json:"mode"`
	TriggerTokens    int    `json:"trigger_tokens"`
	TargetTokens     int    `json:"target_tokens"`
	KeepRecentTokens int    `json:"keep_recent_tokens"`
}

type Retrieval struct {
	TopK       int     `json:"top_k"`
	CandidateK int     `json:"candidate_k"`
	RRFK       int     `json:"rrf_k"`
	MMRLambda  float64 `json:"mmr_lambda"`
	// The optional stages below are pointers with omitempty. A policy that
	// leaves them untouched keeps hashing exactly as it did before.
	Rerank  *RerankPolicy        `json:"rerank,omitempty"`
	Rewrite *RewritePolicy       `json:"rewrite,omitempty"`
	C6      *SemanticCachePolicy `json:"c6,omitempty"`
}

// RerankPolicy bounds the cross-encoder stage. Zero values fall back to the
// documented defaults, so a tenant only names what it wants to change.
type RerankPolicy struct {
	Enabled   bool `json:"enabled"`
	TopIn     int  `json:"top_in,omitempty"`
	TopOut    int  `json:"top_out,omitempty"`
	TimeoutMS int  `json:"timeout_ms,omitempty"`
	// MaxDocChars bounds the excerpt of each candidate sent to the
	// cross-encoder, in characters (runes). Zero uses DefaultRerankMaxDocChars.
	MaxDocChars int `json:"max_doc_chars,omitempty"`
}

// Rerank defaults. The excerpt bound is
// measured, not chosen: a cross-encoder's cost grows with the tokens of every
// (query, document) pair, and on the reference GPU 20 conversational turns at
// ~850 characters cost 319-365 ms p95 per call against 106-149 ms at 160-240.
const (
	DefaultRerankTopIn       = 20
	DefaultRerankTopOut      = 8
	DefaultRerankTimeoutMS   = 150
	DefaultRerankMaxDocChars = 240
	// MinRerankMaxDocChars and MaxRerankMaxDocChars bound max_doc_chars: below
	// the minimum an excerpt cannot hold a sentence, above the maximum one
	// document can exceed a typical 512-token cross-encoder window.
	MinRerankMaxDocChars = 64
	MaxRerankMaxDocChars = 2000
)

// In is the number of fused candidates sent to the reranker.
func (r RerankPolicy) In() int {
	if r.TopIn > 0 {
		return r.TopIn
	}
	return DefaultRerankTopIn
}

// Out is the number of results kept after reranking.
func (r RerankPolicy) Out() int {
	if r.TopOut > 0 {
		return r.TopOut
	}
	return DefaultRerankTopOut
}

// Timeout bounds the rerank call; a miss returns the fused order instead.
func (r RerankPolicy) Timeout() time.Duration {
	ms := r.TimeoutMS
	if ms <= 0 {
		ms = DefaultRerankTimeoutMS
	}
	return time.Duration(ms) * time.Millisecond
}

// DocChars is the per-candidate excerpt bound sent to the reranker.
func (r RerankPolicy) DocChars() int {
	if r.MaxDocChars > 0 {
		return r.MaxDocChars
	}
	return DefaultRerankMaxDocChars
}

// RewritePolicy enables the optional query rewrite. A rewrite spends from its
// own daily budget and never runs on a cache hit.
type RewritePolicy struct {
	Enabled            bool   `json:"enabled"`
	BudgetTokensPerDay *int64 `json:"budget_tokens_per_day,omitempty"`
}

// SemanticCachePolicy opts one tenant into C6, the read-only recall cache.
// C6 stores retrieval results only; the hub never stores generated answers.
type SemanticCachePolicy struct {
	Enabled bool `json:"enabled"`
}

type Capture struct {
	StrictCapture  bool `json:"strict_capture"`
	ExtractEnabled bool `json:"extract_enabled"`
}

// Models is the policy-plane view of the model configuration. Endpoints and
// credentials stay in the process plane; a policy may only name a profile and
// cap what the hub spends on it. Both fields are pointers with omitempty so an
// original policy keeps hashing exactly as it did before this block existed.
type Models struct {
	Summary *SummaryModel `json:"summary,omitempty"`
}

// SummaryModel names the profile used for LLM summaries and the daily token
// ceiling that bounds it.
type SummaryModel struct {
	Profile            string `json:"profile,omitempty"`
	BudgetTokensPerDay *int64 `json:"budget_tokens_per_day,omitempty"`
}

// RateLimit overrides the authenticated request rate for one tenant. Only the
// per-(tenant,user) bucket is tenant-scoped; the pre-auth per-IP bucket stays
// process level because a caller has no tenant before authentication. Nil
// fields keep the process default.
type RateLimit struct {
	PerUserRPS   *float64 `json:"per_user_rps,omitempty"`
	PerUserBurst *int     `json:"per_user_burst,omitempty"`
}

// Default is used when no policy file and no tenant row exist.
func Default() Policy {
	return Policy{
		SchemaVersion: 1,
		Project:       "onemem",
		Storage: Storage{
			Dir:    "~/.onemem",
			Export: Export{Enabled: true, Format: "markdown"},
		},
		Context: Context{
			ModelWindowTokens:    32000,
			ReservedOutputTokens: 4000,
			MaxInputTokens:       28000,
			RecallBudgetTokens:   8000,
			HistoryKeepTokens:    12000,
			BlockBudgetPct: map[string]int{
				"skills": 2, "procedures": 5, "profile": 3,
				"summary": 15, "facts": 10,
			},
		},
		Compaction: Compaction{
			Mode: "host", TriggerTokens: 24000, TargetTokens: 8000, KeepRecentTokens: 6000,
		},
		Retrieval: Retrieval{TopK: 8, CandidateK: 50, RRFK: 60, MMRLambda: 0.7},
		Capture:   Capture{StrictCapture: true, ExtractEnabled: true},
	}
}

// Version is the 12-hex SHA-256 prefix of the canonical JSON encoding.
// Struct field order and Go's sorted map keys make the encoding deterministic.
func Version(p Policy) (string, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])[:12], nil
}

// Allowed block keys for context.block_budget_pct.
var blockKeys = map[string]bool{
	"skills": true, "procedures": true, "profile": true, "summary": true, "facts": true,
}

// BudgetPct returns the configured percentage for a block, or 0.
func (p Policy) BudgetPct(block string) int {
	if p.Context.BlockBudgetPct == nil {
		return 0
	}
	return p.Context.BlockBudgetPct[block]
}
