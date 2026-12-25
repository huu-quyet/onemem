package event

import "encoding/json"

// Kind is one of the eight envelope event kinds frozen for v1.
type Kind string

const (
	KindSessionStart Kind = "session_start"
	KindSessionEnd   Kind = "session_end"
	KindTurn         Kind = "turn"
	KindToolCall     Kind = "tool_call"
	KindToolResult   Kind = "tool_result"
	KindCompaction   Kind = "compaction"
	KindNote         Kind = "note"
	KindDecision     Kind = "decision"
)

// Kinds lists the frozen v1 event kinds in canonical order.
var Kinds = []Kind{
	KindSessionStart, KindSessionEnd, KindTurn, KindToolCall,
	KindToolResult, KindCompaction, KindNote, KindDecision,
}

func (k Kind) Valid() bool {
	switch k {
	case KindSessionStart, KindSessionEnd, KindTurn, KindToolCall,
		KindToolResult, KindCompaction, KindNote, KindDecision:
		return true
	}
	return false
}

// Role is required on turn events and allowed only there.
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleSystem    Role = "system"
	RoleTool      Role = "tool"
)

func (r Role) Valid() bool {
	switch r {
	case RoleUser, RoleAssistant, RoleSystem, RoleTool:
		return true
	}
	return false
}

// SessionSource is the reason a session starts.
type SessionSource string

const (
	SourceStartup SessionSource = "startup"
	SourceResume  SessionSource = "resume"
	SourceClear   SessionSource = "clear"
	SourceCompact SessionSource = "compact"
	SourceFork    SessionSource = "fork"
)

// ZeroBranchID is the reserved branch id: branches are not supported yet.
const ZeroBranchID = "00000000-0000-0000-0000-000000000000"

// Event is the v1 envelope. Pointer fields distinguish "absent" from a valid
// zero value during validation; storage normalizes them.
type Event struct {
	SchemaVersion int    `json:"schema_version"`
	EventID       string `json:"event_id"`
	TenantID      string `json:"tenant_id"`
	UserID        string `json:"user_id"`
	AgentID       string `json:"agent_id"`
	SessionID     string `json:"session_id"`
	BranchID      string `json:"branch_id,omitempty"`
	Seq           *int64 `json:"seq,omitempty"`

	// The host's own ids. A turn is one user request; a run is one execution of
	// an agent inside it, and ParentRunID names the run that started it.
	TurnID      string `json:"turn_id,omitempty"`
	RunID       string `json:"run_id,omitempty"`
	ParentRunID string `json:"parent_run_id,omitempty"`

	Ts   string `json:"ts"`
	Kind Kind   `json:"kind"`
	Role Role   `json:"role,omitempty"`

	Content          *string     `json:"content,omitempty"`
	ContentRef       *ContentRef `json:"content_ref,omitempty"`
	ContentTruncated bool        `json:"content_truncated,omitempty"`

	Tool       *Tool       `json:"tool,omitempty"`
	Tokens     *Tokens     `json:"tokens,omitempty"`
	Session    *Session    `json:"session,omitempty"`
	Compaction *Compaction `json:"compaction,omitempty"`
	Decision   *Decision   `json:"decision,omitempty"`
	Note       *Note       `json:"note,omitempty"`

	Provenance Provenance `json:"provenance"`
	Privacy    *Privacy   `json:"privacy,omitempty"`
	CausedBy   *string    `json:"caused_by,omitempty"`

	Extra map[string]json.RawMessage `json:"extra,omitempty"`
}

type ContentRef struct {
	URI       string `json:"uri"`
	Sha256    string `json:"sha256"`
	Bytes     int64  `json:"bytes"`
	MediaType string `json:"media_type,omitempty"`
	ExpiresAt string `json:"expires_at,omitempty"`
}

type Tool struct {
	CallID     string          `json:"call_id"`
	Name       string          `json:"name"`
	Input      json.RawMessage `json:"input,omitempty"`
	InputRef   *ContentRef     `json:"input_ref,omitempty"`
	OK         *bool           `json:"ok,omitempty"`
	Error      *string         `json:"error,omitempty"`
	DurationMS *int64          `json:"duration_ms,omitempty"`
}

type Tokens struct {
	Input       int64  `json:"input"`
	Output      int64  `json:"output"`
	CachedInput *int64 `json:"cached_input,omitempty"`
}

type Session struct {
	Source          SessionSource `json:"source,omitempty"`
	Reason          string        `json:"reason,omitempty"`
	Cwd             string        `json:"cwd,omitempty"`
	Model           string        `json:"model,omitempty"`
	ParentSessionID string        `json:"parent_session_id,omitempty"`
}

type Compaction struct {
	Phase          string  `json:"phase"`
	Actor          string  `json:"actor"`
	Trigger        string  `json:"trigger"`
	Capture        string  `json:"capture,omitempty"`
	Strategy       string  `json:"strategy,omitempty"`
	Summary        *string `json:"summary,omitempty"`
	CoveredFromSeq *int64  `json:"covered_from_seq,omitempty"`
	CoveredToSeq   *int64  `json:"covered_to_seq,omitempty"`
	TokensBefore   *int64  `json:"tokens_before,omitempty"`
	TokensAfter    *int64  `json:"tokens_after,omitempty"`
	Generation     *int    `json:"generation,omitempty"`
}

type Decision struct {
	Status            string   `json:"status"`
	Rationale         string   `json:"rationale,omitempty"`
	Alternatives      []string `json:"alternatives,omitempty"`
	Scope             string   `json:"scope,omitempty"`
	SupersedesEventID string   `json:"supersedes_event_id,omitempty"`
}

type Note struct {
	Tags       []string `json:"tags,omitempty"`
	Visibility string   `json:"visibility,omitempty"`
	ExpiresAt  string   `json:"expires_at,omitempty"`
}

type Provenance struct {
	Adapter        string      `json:"adapter"`
	AdapterVersion string      `json:"adapter_version,omitempty"`
	HostVersion    string      `json:"host_version,omitempty"`
	HostEventID    string      `json:"host_event_id,omitempty"`
	HostSessionID  string      `json:"host_session_id,omitempty"`
	RawRef         *ContentRef `json:"raw_ref,omitempty"`
}

type Privacy struct {
	PII            []string `json:"pii,omitempty"`
	Redacted       bool     `json:"redacted,omitempty"`
	RetentionClass string   `json:"retention_class,omitempty"`
}
