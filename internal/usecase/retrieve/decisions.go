package retrieve

import (
	"context"

	"github.com/huu-quyet/onemem/internal/domain"
)

// KindDecision is the kind of a recalled register row.
const KindDecision = "decision"

// Confidence of a decision. It has no score of its own: a person accepted it or
// nobody has yet, and min_confidence needs a number to compare with.
const (
	acceptedConfidence = 1.0
	proposedConfidence = 0.5
)

// decisionCandidates is the lexical decision source: what was settled and still
// holds. Like the other lexical sources it widens a query that matches too little.
func (r *Retriever) decisionCandidates(ctx context.Context, scope domain.Scope, q domain.Query, want int) ([]Candidate, error) {
	hits, err := r.Store.RecallDecisions(ctx, scope, q)
	if err != nil {
		return nil, err
	}
	if widen(q, want, len(hits)) {
		loose := q
		loose.Any = true
		more, err := r.Store.RecallDecisions(ctx, scope, loose)
		if err != nil {
			return nil, err
		}
		hits = mergeHits(hits, more, q.Limit, func(h domain.DecisionHit) string { return h.ID })
	}
	return decisionHits(hits, "decision_fts", q.MinConfidence), nil
}

// decisionVectorCandidates finds the decisions a question asks about in other
// words, or in another language.
func (r *Retriever) decisionVectorCandidates(ctx context.Context, scope domain.Scope, q domain.Query, vec []float32) ([]Candidate, error) {
	hits, err := r.Store.RecallDecisionsVector(ctx, scope, q, vec)
	if err != nil {
		return nil, err
	}
	return decisionHits(hits, "decision_vector", q.MinConfidence), nil
}

func decisionHits(hits []domain.DecisionHit, source string, minConfidence float64) []Candidate {
	out := make([]Candidate, 0, len(hits))
	for _, h := range hits {
		confidence := acceptedConfidence
		if h.Status == domain.DecisionProposed {
			confidence = proposedConfidence
		}
		if confidence < minConfidence {
			continue
		}
		c := Candidate{
			ID:         h.ID,
			Kind:       KindDecision,
			Source:     source,
			Rank:       len(out) + 1,
			Score:      h.Score,
			Content:    decisionText(h.Decision),
			Confidence: confidence,
			ValidFrom:  h.CreatedAt,
			ValidTo:    h.ValidTo,
			Provenance: h.SourceEventIDs,
			SessionID:  h.SessionID,
			Status:     h.Status,
		}
		if h.ValidFrom != nil {
			c.ValidFrom = *h.ValidFrom
		}
		out = append(out, c)
	}
	return out
}

// decisionText keeps the reason with the decision, so an agent can tell whether
// it still applies.
func decisionText(d domain.Decision) string {
	if d.Rationale == "" {
		return d.Statement
	}
	return d.Statement + "\nReason: " + d.Rationale
}
