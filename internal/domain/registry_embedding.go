package domain

import (
	"errors"
	"strings"
)

// EmbeddingKindFact is a fact in the embedding queue.
const EmbeddingKindFact = "fact"

// Registry row kinds the embedding queue hands out.
const (
	RegistryKindSkill     = "skill"
	RegistryKindProcedure = "procedure"
	RegistryKindDecision  = "decision"
)

// RegistryWorkItem identifies one decision, or skill or procedure version, that still needs a
// vector. Like WorkItem it carries coordinates only: the worker re-enters the
// tenant scope before it reads the row.
type RegistryWorkItem struct {
	TenantID string
	UserID   string // empty for a shared row
	Kind     string // RegistryKindSkill | RegistryKindProcedure
	ID       string
}

// SkillEmbeddingText is the text the embedding model sees for a skill: the
// selection signal (name, description, when to use), never the body. The body
// is the executable capability; it can be long and is not what a query asks for.
func SkillEmbeddingText(sk Skill) string {
	return joinNonEmpty(sk.Name, sk.Description, sk.WhenToUse)
}

// ProcedureEmbeddingText is the text the embedding model sees for a procedure:
// name, goal and steps. Guards are rendered whole and never ranked, matching
// the lexical index on both backends.
func ProcedureEmbeddingText(p Procedure) string {
	parts := append([]string{p.Name, p.Goal}, p.Steps...)
	return joinNonEmpty(parts...)
}

// DecisionEmbeddingText is the text the embedding model sees for a decision, the
// same fields its full-text index covers.
func DecisionEmbeddingText(d Decision) string {
	return joinNonEmpty(d.Statement, d.Topic, d.Rationale)
}

// SkillSearchText is the body the lexical ranker scores for a skill that
// is still waiting for a vector.
func SkillSearchText(sk Skill) string {
	return sk.Name + " " + sk.Description + " " + sk.WhenToUse + " " + sk.Content
}

// ProcedureSearchText mirrors the PostgreSQL lexical index: name, goal and
// steps. Guards stay out of the ranking text on both backends.
func ProcedureSearchText(p Procedure) string {
	return p.Name + " " + p.Goal + " " + strings.Join(p.Steps, " ")
}

// CheckRegistryEmbedding validates the arguments of SetSkillEmbedding and
// SetProcedureEmbedding before either backend opens a transaction. An empty
// vector is an error: silently accepting it would leave the row pending while
// the caller believes it was written.
func CheckRegistryEmbedding(s Scope, id string, vec []float32) error {
	if s.TenantID == "" {
		return errors.New("store: registry embedding needs a tenant scope")
	}
	if id == "" {
		return errors.New("store: registry embedding needs a row id")
	}
	if len(vec) == 0 {
		return errors.New("store: registry embedding vector is empty")
	}
	return nil
}

func joinNonEmpty(parts ...string) string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, "\n")
}
