package domain

import (
	"errors"
	"strings"
	"time"

	"github.com/huu-quyet/onemem/internal/domain/fts"
)

// Registry lifecycle states. A row enters as draft, may be measured as shadow,
// becomes visible to the context window only through an explicit promotion, and
// ends as deprecated. Nothing promotes a row straight from an event.
const (
	RegistryDraft      = "draft"
	RegistryShadow     = "shadow"
	RegistryActive     = "active"
	RegistryDeprecated = "deprecated"
)

// ErrBadRegistryState reports a lifecycle transition the registry refuses, such
// as activating a row that is already deprecated.
var ErrBadRegistryState = errors.New("bad_registry_state")

// Skill is one versioned row of the skill registry. Content is the capability
// body: the hub stores and returns it, the host decides whether to run it.
type Skill struct {
	ID             string
	Owner          Owner
	Name           string
	Version        int
	Description    string
	WhenToUse      string
	Content        string
	ContentRef     []byte
	Tags           []string
	AgentIDs       []string
	Domains        []string
	Status         string
	SupersedesID   string
	SourceEventIDs []string
	EmbeddingModel string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// SkillInput describes a new skill version. Status must be draft or shadow:
// activation is a separate, confirmed transition.
type SkillInput struct {
	Owner          Owner // zero means the calling user
	Name           string
	Description    string
	WhenToUse      string
	Content        string
	ContentRef     []byte
	Tags           []string
	AgentIDs       []string
	Domains        []string
	Status         string
	SourceEventIDs []string
}

// Procedure is one versioned row of the procedure registry. Steps, guards and
// branches are pure data; guards are never cut by the context budget.
type Procedure struct {
	ID                string
	Owner             Owner
	Name              string
	Version           int
	Goal              string
	Steps             []string
	Preconditions     []string
	SuccessCriteria   []string
	Guards            []string
	Branches          []string
	Domains           []string
	Agents            []string
	Status            string
	ShadowRuns        int
	ShadowSuccesses   int
	ShadowSuccessRate float64
	SourceEventIDs    []string
	EmbeddingModel    string
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

// ProcedureInput describes a new procedure version. Status must be draft or
// shadow: activation is a separate, confirmed transition.
type ProcedureInput struct {
	Owner           Owner // zero means the calling user
	Name            string
	Goal            string
	Steps           []string
	Preconditions   []string
	SuccessCriteria []string
	Guards          []string
	Branches        []string
	Domains         []string
	Agents          []string
	Status          string
	SourceEventIDs  []string
}

// RegistryQuery filters a registry listing or a selection search. An empty
// Statuses means every state is listed; selection passes the states the caller
// is willing to inject.
type RegistryQuery struct {
	Name     string
	Statuses []string
	AgentID  string
	Domains  []string
	Limit    int
}

// SkillHit is one skill ranked against a query.
type SkillHit struct {
	Skill Skill
	Score float64
}

// ProcedureHit is one procedure ranked against a query.
type ProcedureHit struct {
	Procedure Procedure
	Score     float64
}

// ProcedureRun is one start/finish record of a procedure execution.
type ProcedureRun struct {
	ID          string
	ProcedureID string
	SessionID   string
	Status      string
	Outcome     []byte
	EventIDs    []string
	StartedAt   time.Time
	FinishedAt  *time.Time
}

// ProcedureRunInput starts a run. The run is created in state running; the
// counters on the procedure move only when the run finishes.
type ProcedureRunInput struct {
	ProcedureID string
	SessionID   string
	EventIDs    []string
}

// ProcedureRunFinish closes a run with its outcome and supporting events.
type ProcedureRunFinish struct {
	Status   string
	Outcome  []byte
	EventIDs []string
}

// Episode is one deterministic task window of a session: the goal came from the
// user turn that opened it, the actions are the tool calls inside it, and the
// outcome is the last observation before the window closed.
type Episode struct {
	ID        string
	AgentID   string
	SessionID string
	Goal      string
	Actions   []string
	Outcome   string
	EventIDs  []string
	StartedAt time.Time
	EndedAt   time.Time
}

// EpisodeInput is one projected window. ID and the timestamps are derived from
// the events, so re-projecting the same session yields identical rows.
type EpisodeInput struct {
	ID        string
	AgentID   string
	SessionID string
	Goal      string
	Actions   []string
	Outcome   string
	EventIDs  []string
	StartedAt time.Time
	EndedAt   time.Time
}

// EpisodeQuery filters episode reads.
type EpisodeQuery struct {
	SessionID string
	Limit     int
}

// ScoreText ranks a registry body against a query by counting how many query
// terms the body contains. It scores rows that
// have no vector yet, next to rows ranked by vector distance.
func ScoreText(body, query string) float64 {
	terms := fts.Terms(query)
	if len(terms) == 0 {
		return 0
	}
	lowered := strings.ToLower(body)
	hits := 0
	for _, term := range terms {
		if strings.Contains(lowered, term) {
			hits++
		}
	}
	if hits == 0 {
		return 0
	}
	return float64(hits) / float64(len(terms))
}

// PromoteGate is the evidence a procedure must show before it becomes active.
type PromoteGate struct {
	MinRuns int
	MinRate float64
	// MinUsers counts the users it worked for. It applies to shared procedures only.
	MinUsers int
}
