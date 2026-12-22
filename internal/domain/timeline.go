package domain

import "time"

// SessionQuery selects a user's sessions, newest first. Zero fields do not
// filter.
type SessionQuery struct {
	AgentID       string
	HostSessionID string
	From, To      time.Time     // bounds on StartedAt: From included, To excluded
	Before        SessionCursor // continue after this row
	Limit         int
}

// SessionCursor is the position of a session in a newest-first listing.
type SessionCursor struct {
	StartedAt time.Time
	ID        string
}

// TimelineQuery selects part of one session's journal.
type TimelineQuery struct {
	SessionID string
	TurnID    string
	RunID     string
	AfterSeq  int64 // -1 starts at the beginning
	Limit     int
}

// RunSummary describes the events of one run within a turn. It is computed from
// the journal, so forgetting or expiring events is reflected at once. RunID is
// empty for a turn whose events name no run.
type RunSummary struct {
	TurnID       string    `json:"turn_id,omitempty"`
	RunID        string    `json:"run_id,omitempty"`
	ParentRunID  string    `json:"parent_run_id,omitempty"`
	AgentID      string    `json:"agent_id"`
	FirstSeq     int64     `json:"first_seq"`
	LastSeq      int64     `json:"last_seq"`
	StartedAt    time.Time `json:"started_at"`
	EndedAt      time.Time `json:"ended_at"`
	Events       int       `json:"events"`
	ToolCalls    int       `json:"tool_calls"`
	ToolErrors   int       `json:"tool_errors"`
	InputTokens  int64     `json:"input_tokens"`
	OutputTokens int64     `json:"output_tokens"`
}
