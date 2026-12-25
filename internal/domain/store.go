// Package domain holds the memory model: entities, their pure rules and the
// errors every layer shares. It knows nothing about storage or transport.
// A Scope always comes from a verified credential, never from a request body.
package domain

import (
	"errors"
	"math"
	"time"
)

var (
	ErrSeqConflict     = errors.New("seq_conflict")
	ErrUnknownSession  = errors.New("unknown_session")
	ErrSessionMismatch = errors.New("session_mismatch")
	ErrNotFound        = errors.New("not_found")
	// ErrEventConflict reports an event id that is already stored with other content.
	ErrEventConflict = errors.New("event_id_conflict")
	// ErrMixedSessions reports a batch whose events name more than one session.
	ErrMixedSessions = errors.New("batch mixes sessions")
	// ErrForgottenSource reports that a candidate's source events were
	// forgotten or redacted after the candidate was written. Accepting it would
	// resurrect text the user asked to erase.
	ErrForgottenSource = errors.New("forgotten_source")
	// ErrTooSlow reports a query that was stopped because it took too long.
	ErrTooSlow = errors.New("the query took too long")
	// ErrBadSelector reports a forget selector that names nothing or too much.
	ErrBadSelector = errors.New("forget: exactly one selector is required")
	// ErrBadCandidateState reports a status transition the lifecycle does not
	// allow (for example rejecting an already accepted candidate).
	ErrBadCandidateState = errors.New("bad_candidate_state")
)

// Scope is the verified principal.
type Scope struct {
	TenantID  string
	UserID    string
	AgentID   string
	SessionID string
	// ScopeKey is the adapter-computed project key of the requesting context.
	// Project-scoped facts and decisions are visible only when this key matches
	// theirs; a request without a key sees no project-scoped rows at all.
	ScopeKey string
	// CanShare lets the principal change memory owned by a group, an agent or the
	// whole tenant. Reading shared memory does not need it.
	CanShare bool
	// Groups are the groups the credential vouches for in this request. The stored
	// memberships of the user count as well.
	Groups GroupRefs
	// ServiceID is the service principal acting for UserID, kept for the audit log.
	ServiceID string
}

// Session is the hub-side session row (branch_id is always zero).
type Session struct {
	ID              string
	TenantID        string
	UserID          string
	AgentID         string
	HostSessionID   string
	ParentSessionID string
	Source          string
	Status          string
	Cwd             string
	Model           string
	LastSeq         int64
	StartedAt       time.Time
	EndedAt         *time.Time
}

// AcceptedEvent reports an event written with its assigned seq.
type AcceptedEvent struct {
	EventID string
	Seq     int64
}

// RejectedEvent reports one invalid item inside a batch.
type RejectedEvent struct {
	Index   int
	Code    string
	Message string
}

// Receipt is the write result; duplicates are a success, not an error.
type Receipt struct {
	Accepted   []AcceptedEvent
	Duplicates []AcceptedEvent
	Rejected   []RejectedEvent
}

// Query filters a fact recall. Limit is capped by the policy layer.
type Query struct {
	Text          string
	Limit         int
	MinConfidence float64
	Kinds         []string
	// Any relaxes the lexical match: false requires every query term (AND),
	// true accepts any term (OR). The retriever tries AND first and retries
	// with Any when a natural-language question matches nothing.
	Any bool
	// ValidAt, when set, returns facts that were valid at that instant
	// (valid_from <= ValidAt < valid_to) instead of only the current ones.
	// Tombstoned facts (tx_to set) are never returned.
	ValidAt *time.Time
	// Proposed adds decisions nobody has accepted yet to a decision recall.
	Proposed bool
}

// FactHit is one recalled fact with provenance. Vector is set only by the
// vector source; the fusion stage uses it for MMR and drops it before render.
type FactHit struct {
	ID             string     `json:"id"`
	Kind           string     `json:"kind"`
	Statement      string     `json:"statement"`
	Confidence     float64    `json:"confidence"`
	ValidFrom      time.Time  `json:"valid_from"`
	ValidTo        *time.Time `json:"valid_to,omitempty"`
	SourceEventIDs []string   `json:"source_event_ids,omitempty"`
	Score          float64    `json:"score,omitempty"`
	Vector         []float32  `json:"vector,omitempty"`
	Tags           []string   `json:"tags,omitempty"`
}

// EventHit is one journal match from the event FTS source. It carries the
// session id so callers can attribute a hit back to the session it came from.
type EventHit struct {
	ID        string
	SessionID string
	Kind      string
	Ts        time.Time
	Content   string
	Score     float64
}

// QuerySample is one historical user query, used to prewarm the retrieval
// cache for a returning session.
type QuerySample struct {
	SessionID string
	Text      string
}

// Profile is the active profile document for a scope, when one exists. Content
// is the typed JSON object the caller wrote; Rendered is the exact text that
// block [4] injects, and SourceEventIDs is the provenance chain.
type Profile struct {
	ID             string
	Version        int
	Content        []byte
	Rendered       string
	TokenCount     int
	SourceEventIDs []string
	UpdatedAt      time.Time
}

// ProfileInput is one profile version to write. Content must be a JSON object.
type ProfileInput struct {
	Content        []byte
	Rendered       string
	TokenCount     int
	SourceEventIDs []string
}

// Decision is one row of the decision register. ConfirmedBy is never taken from
// the request: the server fills it with the authenticated principal.
type Decision struct {
	ID        string
	Statement string
	Status    string
	// Topic is the free-text subject the decision is about (for example
	// "storage"); Scope is its visibility (user or project).
	Topic          string
	Rationale      string
	Alternatives   []string
	Scope          string
	ScopeKey       string
	ConfirmedBy    string
	ConfirmedAt    *time.Time
	SessionID      string
	EventID        string
	SourceEventIDs []string
	// ValidFrom and ValidTo bound the time the decision was in force. Both are
	// nil for one that was never accepted.
	ValidFrom *time.Time
	ValidTo   *time.Time
	CreatedAt time.Time
}

// Decision statuses.
const (
	DecisionProposed   = "proposed"
	DecisionAccepted   = "accepted"
	DecisionRejected   = "rejected"
	DecisionSuperseded = "superseded"
)

// DecisionHit is one register match with its lexical score.
type DecisionHit struct {
	Decision
	Score float64
}

// Lesson is a durable lesson learned, projected from the note or decision that
// carried the x-exp.lesson payload.
type Lesson struct {
	ID             string
	Statement      string
	Mistake        string
	Guard          string
	Scope          string
	ScopeKey       string
	DecisionID     string
	EventID        string
	Confidence     float64
	SourceEventIDs []string
	CreatedAt      time.Time
}

// LessonHit is a lesson with its lexical score.
type LessonHit struct {
	Lesson
	Score float64
}

// ForgetSelector picks rows to tombstone. Exactly one selector is required:
// event ids, fact ids, a session, a semantic query, or a cut-off timestamp.
type ForgetSelector struct {
	EventIDs  []string
	FactIDs   []string
	SessionID string
	// Query forgets facts whose statement matches the lexical query. Because
	// the match is heuristic, the HTTP layer defaults dry_run to true for it.
	Query string
	// Before forgets facts created before this instant (retention-style
	// cleanup); the journal is left intact.
	Before *time.Time
}

// PurgeResult counts the short-retention rows one batch redacted.
type PurgeResult struct {
	TenantID string
	Facts    int
	Events   int
	// Episodes counts task windows deleted because they cite a purged event:
	// an episode copies turn text, tool input and output, so it cannot outlive
	// the journal content it was projected from.
	Episodes int
	// Decisions, Lessons and Habits count rows deleted for the same reason.
	Decisions int
	Lessons   int
	Habits    int
}

// ForgetResult counts what a forget request changed (or would change).
type ForgetResult struct {
	ReceiptID   string
	Tombstones  int
	FactsClosed int
	// Candidates counts pending candidates deleted because they cited a
	// forgotten event; Derived counts rendered copies (cache prefixes, context
	// blocks, query text, episodes) and rows written from it, such as the user's
	// own skills, that were purged or redacted.
	Candidates int
	Derived    int
}

// IdempotencyRecord is the stored outcome of a request made with an
// Idempotency-Key: the hash detects a reused key with another payload, Status
// and Body are replayed verbatim to a retry.
type IdempotencyRecord struct {
	RequestSHA256 []byte
	Status        int
	Body          []byte // JSON
}

// IndexMeta is the deployment-wide vector configuration: which model produced
// the stored vectors, at what width, and a counter that changes whenever the
// index is re-initialized so caches keyed on it go stale.
type IndexMeta struct {
	Model   string
	Dim     int
	Version int64
	// Backend names the external index that proposes facts; empty means pgvector.
	Backend string
}

// WorkItem identifies one row that still needs an embedding. It carries only
// coordinates: the worker re-enters the tenant scope before touching content.
type WorkItem struct {
	TenantID string
	UserID   string
	FactID   string
}

// Candidate is one extracted proposal awaiting review. Payload is the extractor
// output (subject/predicate/object/valid_from/…) as JSON so a new kind does not
// need a migration.
type Candidate struct {
	ID             string
	TenantID       string
	UserID         string
	SessionID      string
	Kind           string // proposed_kind: fact | profile | decision
	Payload        []byte
	Confidence     float64
	DedupeKey      string
	Status         string // pending | accepted | rejected | merged
	PromptVersion  string
	Model          string
	SourceEventIDs []string
	CreatedAt      time.Time
	ReviewedAt     *time.Time
}

// CandidateInput is one candidate to persist. InsertCandidate is idempotent on
// (tenant, user, DedupeKey): only the first write returns created=true.
type CandidateInput struct {
	SessionID      string
	Kind           string
	Payload        []byte
	Confidence     float64
	DedupeKey      string
	PromptVersion  string
	Model          string
	SourceEventIDs []string
}

// FactInput is one memory to write when a candidate is accepted.
type FactInput struct {
	Statement      string
	Kind           string // memory_facts.kind: fact | preference | event | …
	Subject        string
	Predicate      string
	Object         string
	Confidence     float64
	ValidFrom      time.Time
	SourceEventIDs []string
	SessionID      string
	PromptVersion  string
	Model          string
	// ReinforceRate is the policy's extract.reinforce_rate, applied when the
	// fact restates a live one (ReinforceConfidence). Zero uses the default.
	ReinforceRate float64
	Tags          []string
	AgentID       string
}

// Consolidation outcomes.
const (
	OutcomeInserted   = "inserted"
	OutcomeMerged     = "merged"
	OutcomeSuperseded = "superseded"
	OutcomeDuplicate  = "duplicate"
)

// ConsolidationResult reports what accepting one candidate changed.
type ConsolidationResult struct {
	CandidateID  string
	FactID       string
	Outcome      string
	SupersededID string
}

// JobInput is one queued extraction window.
type JobInput struct {
	Kind        string // extract | consolidate
	Trigger     string // turn | session_end | manual | scheduled
	SessionID   string
	WindowStart time.Time
	WindowEnd   time.Time
}

// JobClaim identifies one leased job. It carries only coordinates: the worker
// re-enters the tenant scope before reading anything else.
type JobClaim struct {
	JobID    string
	TenantID string
	UserID   string
}

// Job is one stored extraction window. A worker claims a coordinate, then reads
// the job inside the tenant scope to learn which window it covers.
type Job struct {
	ID          string
	Kind        string
	Trigger     string
	SessionID   string
	Status      string
	WindowStart time.Time
	WindowEnd   time.Time
	Attempts    int
	Stats       []byte
	Error       string
}

// MaxJobAttempts caps how many times one extraction job is leased. A job that
// keeps failing (or keeps crashing its worker) ends as failed instead of
// blocking its user's queue forever.
const MaxJobAttempts = 5

// FactDecay is the confidence decay the consolidator applies to live facts:
//
//	c' = max(Floor, c · 2^(−Δt / HalfLife))   when c > Floor
//
// where Δt is the time since the fact was last decayed (its creation the first
// time). Facts are touched at most once per MinStep, so the decay is applied in
// steps; because the factor is multiplicative the steps compose exactly. A fact
// at or below Floor is never changed, so decay cannot raise a confidence.
type FactDecay struct {
	Now      time.Time
	HalfLife time.Duration
	Floor    float64
	MinStep  time.Duration
}

// Factor is the multiplier for an age of elapsed under d.
func (d FactDecay) Factor(elapsed time.Duration) float64 {
	if d.HalfLife <= 0 || elapsed <= 0 {
		return 1
	}
	return math.Exp2(-float64(elapsed) / float64(d.HalfLife))
}

// Apply returns the decayed confidence of c after elapsed.
func (d FactDecay) Apply(c float64, elapsed time.Duration) float64 {
	if c <= d.Floor {
		return c
	}
	out := c * d.Factor(elapsed)
	if out < d.Floor {
		out = d.Floor
	}
	return out
}

// BudgetCapability names a metered model capability.
const (
	CapabilityExtract = "extract"
)
