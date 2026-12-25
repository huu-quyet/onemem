package domain

import (
	"errors"
	"slices"
	"time"
)

// RecallTrace says which memories answered one recall and how they were found. It
// holds ids and scores, never the question or the content.
type RecallTrace struct {
	ID        string
	UserID    string
	AgentID   string
	SessionID string
	// TurnID and RunID are the caller's own ids, the ones it puts on the events of
	// the turn that asked.
	TurnID   string
	RunID    string
	ScopeKey string
	// Kinds is what the caller asked for; empty means the default kinds.
	Kinds []string
	Items []TracedItem
	// Cache is the layer that answered; empty means retrieval ran.
	Cache         string
	PolicyVersion string
	IndexVersion  string
	Degraded      []string
	Latency       time.Duration
	CreatedAt     time.Time
	// SourceEventIDs are the events behind the items, so that forgetting one
	// also removes the trace.
	SourceEventIDs []string
	// Feedback is filled on read.
	Feedback []RecallFeedback
}

// TracedItem is one recalled memory. The JSON names are the storage format.
type TracedItem struct {
	ID      string   `json:"id"`
	Kind    string   `json:"kind"`
	Rank    int      `json:"rank"`
	Score   float64  `json:"score"`
	Sources []string `json:"sources,omitempty"`
}

// RecallTraceQuery pages through traces, newest first.
type RecallTraceQuery struct {
	SessionID string
	AgentID   string
	TurnID    string
	RunID     string
	// Before is the id of the last trace of the previous page.
	Before string
	Limit  int
}

// RecallFeedback is a verdict on one item, or on the whole answer when ItemID is
// empty.
type RecallFeedback struct {
	ItemID    string
	Verdict   string
	CreatedAt time.Time
}

// ErrItemNotInRecall means the feedback names an item the recall did not return.
var ErrItemNotInRecall = errors.New("item_not_in_recall")

// Verdicts on a recalled memory.
var recallVerdicts = []string{"useful", "irrelevant", "wrong", "outdated"}

// ValidRecallVerdict reports whether v is a known verdict.
func ValidRecallVerdict(v string) bool { return slices.Contains(recallVerdicts, v) }
