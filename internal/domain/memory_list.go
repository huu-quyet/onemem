package domain

import "time"

// The kinds of stored memory that can be listed.
const (
	ListFacts      = "fact"
	ListDecisions  = "decision"
	ListLessons    = "lesson"
	ListCandidates = "candidate"
)

// MemoryQuery pages through what is stored about a user, newest first.
type MemoryQuery struct {
	Kind string
	// Status is current or past for facts, and the stored status for decisions and
	// candidates. Empty means every status.
	Status string
	// IDs and Text narrow the list; so do SessionID and TurnID, to what was written
	// from the events of a session or of one of its turns.
	IDs       []string
	Text      string
	SessionID string
	TurnID    string
	Before    SessionCursor
	Limit     int
}

// MemoryRecord is one fact, decision, lesson or candidate as it is stored.
type MemoryRecord struct {
	ID         string
	Status     string
	Content    string
	Subject    string
	Relation   string
	Object     string
	Topic      string
	Rationale  string
	Mistake    string
	Guard      string
	Replaces   string
	ScopeKey   string
	Confidence float64
	EventIDs   []string
	CreatedAt  time.Time
	ValidFrom  *time.Time
	ValidTo    *time.Time
}

// AgentActivity is what one agent stored for a user.
type AgentActivity struct {
	AgentID    string
	Sessions   int64
	Events     int64
	LastActive time.Time
}

// MemoryOverview counts what is stored about a user.
type MemoryOverview struct {
	Facts             int64
	PendingCandidates int64
	Decisions         int64
	Lessons           int64
	Recalls           int64
	Agents            []AgentActivity
}
