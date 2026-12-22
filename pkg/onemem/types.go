package onemem

import (
	"encoding/json"
	"time"

	"github.com/huu-quyet/onemem/internal/domain/event"
)

// Event is one v1 memory event. It is the same envelope the server validates,
// so a client can build any kind the API accepts. The envelope is frozen at
// schema_version 1: the aliases below expose its nested blocks under exported
// names without copying them, so they cannot drift from what the hub parses.
type Event = event.Event

// Nested blocks of the v1 envelope. They are aliases, not copies.
type (
	// Kind is one of the eight v1 event kinds.
	Kind = event.Kind
	// Role is the speaker of a turn event.
	Role = event.Role
	// SessionSource is why a session started.
	SessionSource = event.SessionSource
	// ContentRef points at content the adapter stored elsewhere.
	ContentRef = event.ContentRef
	// Tool is the tool block of tool_call and tool_result events.
	Tool = event.Tool
	// Tokens is the token usage of a turn.
	Tokens = event.Tokens
	// Session is the session block of session_start and session_end events.
	Session = event.Session
	// Compaction is the compaction block of compaction events.
	Compaction = event.Compaction
	// Decision is the decision block of decision events.
	Decision = event.Decision
	// Note is the note block of note events.
	Note = event.Note
	// EventProvenance names the adapter and host that produced an event. It is
	// distinct from [Provenance], which lists the events a recalled item came from.
	EventProvenance = event.Provenance
	// Privacy carries the PII markers of an event.
	Privacy = event.Privacy
)

// The v1 event kinds.
const (
	KindSessionStart = event.KindSessionStart
	KindSessionEnd   = event.KindSessionEnd
	KindTurn         = event.KindTurn
	KindToolCall     = event.KindToolCall
	KindToolResult   = event.KindToolResult
	KindCompaction   = event.KindCompaction
	KindNote         = event.KindNote
	KindDecision     = event.KindDecision
)

// Turn roles.
const (
	RoleUser      = event.RoleUser
	RoleAssistant = event.RoleAssistant
	RoleSystem    = event.RoleSystem
	RoleTool      = event.RoleTool
)

// Session sources.
const (
	SourceStartup = event.SourceStartup
	SourceResume  = event.SourceResume
	SourceClear   = event.SourceClear
	SourceCompact = event.SourceCompact
	SourceFork    = event.SourceFork
)

// ZeroBranchID is the only branch id v1 accepts.
const ZeroBranchID = event.ZeroBranchID

// Accepted reports one event the hub stored, with the sequence number it
// received.
type Accepted struct {
	EventID string `json:"event_id"`
	Seq     int64  `json:"seq"`
}

// Rejected reports one event of a batch the hub refused. The batch is not
// rolled back, so a caller must resend only the rejected indexes after fixing
// them.
type Rejected struct {
	Index   int    `json:"index"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Receipt is the outcome of a Remember call.
type Receipt struct {
	Accepted   []Accepted `json:"accepted"`
	Duplicates []Accepted `json:"duplicates"`
	Rejected   []Rejected `json:"rejected,omitempty"`
	ReceivedAt time.Time  `json:"received_at"`
	RequestID  string     `json:"request_id"`
}

// Filters narrow a recall without rewriting the query.
type Filters struct {
	MinConfidence float64  `json:"min_confidence,omitempty"`
	ValidAt       string   `json:"valid_at,omitempty"`
	Tags          []string `json:"tags,omitempty"`
}

// RecallRequest asks for the memories relevant to Query.
type RecallRequest struct {
	Query          string   `json:"query"`
	AgentID        string   `json:"-"`
	SessionID      string   `json:"-"`
	BudgetTokens   int      `json:"budget_tokens,omitempty"`
	Kinds          []string `json:"kinds,omitempty"`
	Filters        Filters  `json:"filters,omitempty"`
	TopK           int      `json:"top_k,omitempty"`
	IncludeContext bool     `json:"include_context,omitempty"`
}

// Provenance lists the events a recalled item was derived from.
type Provenance struct {
	EventIDs []string `json:"event_ids"`
}

// RecallItem is one memory the hub returned.
type RecallItem struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind"`
	Content    string     `json:"content"`
	Score      float64    `json:"score"`
	Confidence float64    `json:"confidence"`
	ValidFrom  *time.Time `json:"valid_from,omitempty"`
	ValidTo    *time.Time `json:"valid_to,omitempty"`
	Provenance Provenance `json:"provenance"`
	Tokens     int        `json:"tokens"`
}

// ContextBlock names one block of the rendered context.
type ContextBlock struct {
	ID     string `json:"id"`
	Tokens int    `json:"tokens"`
}

// RecallContext is the token-budgeted context the hub rendered from the items.
type RecallContext struct {
	Rendered string         `json:"rendered"`
	Tokens   int            `json:"tokens"`
	Blocks   []ContextBlock `json:"blocks"`
}

// CacheInfo describes the server-side caches that served the recall.
type CacheInfo struct {
	C3       string `json:"c3"`
	C6       string `json:"c6,omitempty"`
	EpochHot int64  `json:"epoch_hot"`
	// Hint marks the provider-cacheable prefix of the rendered context. It is
	// kept raw because only provider adapters interpret it.
	Hint json.RawMessage `json:"hint,omitempty"`
}

// RecallResponse is the hub's answer to a recall.
type RecallResponse struct {
	Items     []RecallItem   `json:"items"`
	Context   *RecallContext `json:"context,omitempty"`
	Cache     CacheInfo      `json:"cache"`
	Degraded  []string       `json:"degraded,omitempty"`
	RequestID string         `json:"request_id"`
}

// ForgetSelector names what to forget. At least one field must be set.
type ForgetSelector struct {
	EventIDs  []string `json:"event_ids,omitempty"`
	FactIDs   []string `json:"fact_ids,omitempty"`
	SessionID string   `json:"session_id,omitempty"`
}

// ForgetRequest asks the hub to forget memories. DryRun reports what would be
// forgotten without hiding anything.
type ForgetRequest struct {
	Selector ForgetSelector `json:"selector"`
	Reason   string         `json:"reason,omitempty"`
	DryRun   bool           `json:"dry_run"`
	// IdempotencyKey is sent as the Idempotency-Key header. When empty the
	// client generates one per call and reuses it across its own retries, so a
	// retried forget never runs twice.
	IdempotencyKey string `json:"-"`
}

// ForgetResult is the receipt of a forget.
type ForgetResult struct {
	ReceiptID    string `json:"receipt_id"`
	Tombstones   int    `json:"tombstones"`
	FactsClosed  int    `json:"facts_closed"`
	Candidates   int    `json:"candidates,omitempty"`
	CachePurged  bool   `json:"cache_purged"`
	PurgePending bool   `json:"purge_pending"`
	DryRun       bool   `json:"dry_run"`
	RequestID    string `json:"request_id"`
}

// CompactRequest asks the hub to compact one session. Mode is "summary" (the
// default) or "truncate".
type CompactRequest struct {
	SessionID    string `json:"session_id"`
	TargetTokens int    `json:"target_tokens,omitempty"`
	Mode         string `json:"mode,omitempty"`
	// IdempotencyKey works as on [ForgetRequest].
	IdempotencyKey string `json:"-"`
}

// EventRange is the sequence range a compaction covered.
type EventRange struct {
	FromSeq int64 `json:"from_seq"`
	ToSeq   int64 `json:"to_seq"`
}

// CompactResult is the outcome of a compaction.
type CompactResult struct {
	Summary        string     `json:"summary"`
	Generation     int        `json:"generation"`
	Tokens         int        `json:"tokens"`
	Strategy       string     `json:"strategy"`
	Degraded       []string   `json:"degraded,omitempty"`
	EventRange     EventRange `json:"event_range"`
	CacheEpochCold int64      `json:"cache_epoch_cold"`
	RequestID      string     `json:"request_id"`
}

// Profile is the active profile of one user and agent, as GET /v1/profile
// returns it.
type Profile struct {
	ID             string          `json:"id"`
	Version        int             `json:"version"`
	Content        json.RawMessage `json:"content,omitempty"`
	Rendered       string          `json:"rendered"`
	TokenCount     int             `json:"token_count"`
	SourceEventIDs []string        `json:"source_event_ids"`
	UpdatedAt      time.Time       `json:"updated_at"`
	RequestID      string          `json:"-"`
}

// RetainRequest sends plain messages to POST /v1/memories. The hub builds the
// event envelopes, so any agent loop can store memory without Event v1.
// Send Content (one user message) or Messages, not both.
type RetainRequest struct {
	// AgentID is any id matching ^[a-z][a-z0-9-]{1,31}$. Empty uses the
	// credential's agent, else "api-client".
	AgentID string `json:"agent_id,omitempty"`
	// SessionID is the caller's own session or thread name, or a UUID.
	// Empty means "default".
	SessionID string `json:"session_id,omitempty"`
	// TurnID, RunID and ParentRunID are the caller's own ids for the user
	// request and the agent execution that produced these messages.
	TurnID      string         `json:"turn_id,omitempty"`
	RunID       string         `json:"run_id,omitempty"`
	ParentRunID string         `json:"parent_run_id,omitempty"`
	Content     string         `json:"content,omitempty"`
	Messages    []Message      `json:"messages,omitempty"`
	Metadata    map[string]any `json:"metadata,omitempty"`
	// Replay imports messages whose timestamps are more than 24 h old.
	Replay bool `json:"-"`
}

// Message is one conversation message to retain.
type Message struct {
	// ID makes a retry idempotent; leave it empty to always record a new turn.
	ID        string `json:"id,omitempty"`
	Role      string `json:"role"`
	Content   string `json:"content"`
	Timestamp string `json:"timestamp,omitempty"`
}

// RetainReceipt is the receipt of POST /v1/memories. SessionID is the hub
// session UUID to pass to Recall or Compact.
type RetainReceipt struct {
	SessionID  string     `json:"session_id"`
	AgentID    string     `json:"agent_id"`
	Accepted   []Accepted `json:"accepted"`
	Duplicates []Accepted `json:"duplicates"`
	Rejected   []Rejected `json:"rejected,omitempty"`
	ReceivedAt time.Time  `json:"received_at"`
	RequestID  string     `json:"request_id"`
}
