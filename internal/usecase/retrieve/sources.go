package retrieve

import (
	"context"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/fts"
	"github.com/huu-quyet/onemem/internal/domain/llm"
)

// DefaultEmbedDeadline bounds the query embedding on the recall hot path. A
// model that is slower than this degrades the response instead of delaying it.
const DefaultEmbedDeadline = llm.DefaultQueryTimeout

// embedDeadline picks the hot-path deadline: an explicit Retriever setting,
// else the embedder's configured ONEMEM_EMBEDDING_QUERY_TIMEOUT_MS, else 50 ms.
func (r *Retriever) embedDeadline() time.Duration {
	if r.EmbedDeadline > 0 {
		return r.EmbedDeadline
	}
	if qt, ok := r.Embedder.(llm.QueryTimeouter); ok {
		if d := qt.QueryTimeout(); d > 0 {
			return d
		}
	}
	return DefaultEmbedDeadline
}

// factCandidates is the lexical fact source. It keeps the P0 behaviour: an
// all-terms query that matches nothing is retried as any-term.
func (r *Retriever) factCandidates(ctx context.Context, scope domain.Scope, q domain.Query, want int) ([]Candidate, error) {
	hits, err := r.Store.RecallFacts(ctx, scope, q)
	if err != nil {
		return nil, err
	}
	if widened := widen(q, want, len(hits)); widened {
		any := q
		any.Any = true
		more, err := r.Store.RecallFacts(ctx, scope, any)
		if err != nil {
			return nil, err
		}
		hits = mergeFacts(hits, more, q.Limit)
	}
	out := make([]Candidate, 0, len(hits))
	for i, h := range hits {
		out = append(out, Candidate{
			ID:         h.ID,
			Kind:       h.Kind,
			Source:     "fact_fts",
			Rank:       i + 1,
			Score:      h.Score,
			Content:    h.Statement,
			Confidence: h.Confidence,
			ValidFrom:  h.ValidFrom,
			ValidTo:    h.ValidTo,
			Provenance: h.SourceEventIDs,
			Vector:     h.Vector,
			Tags:       h.Tags,
		})
	}
	return out, nil
}

// eventCandidates is the journal source: the words the user actually wrote,
// which a fact store may never have extracted.
func (r *Retriever) eventCandidates(ctx context.Context, scope domain.Scope, q domain.Query, want int) ([]Candidate, error) {
	hits, err := r.Store.RecallEvents(ctx, scope, q)
	if err != nil {
		return nil, err
	}
	if widened := widen(q, want, len(hits)); widened {
		any := q
		any.Any = true
		more, err := r.Store.RecallEvents(ctx, scope, any)
		if err != nil {
			return nil, err
		}
		hits = mergeEvents(hits, more, q.Limit)
	}
	out := make([]Candidate, 0, len(hits))
	for i, h := range hits {
		out = append(out, Candidate{
			ID:         h.ID,
			Kind:       "event",
			Source:     "event_fts",
			Rank:       i + 1,
			Score:      h.Score,
			Content:    h.Content,
			Provenance: []string{h.ID},
			SessionID:  h.SessionID,
			At:         h.Ts,
		})
	}
	return out, nil
}

// vectorCandidates is the semantic source. It returns no candidates when the
// query cannot be embedded; the caller reports the degrade code.
func (r *Retriever) vectorCandidates(ctx context.Context, scope domain.Scope, q domain.Query, vec []float32) ([]Candidate, error) {
	if len(vec) == 0 {
		return nil, nil
	}
	hits, err := r.Store.RecallFactsVector(ctx, scope, q, vec)
	if err != nil {
		return nil, err
	}
	out := make([]Candidate, 0, len(hits))
	for i, h := range hits {
		out = append(out, Candidate{
			ID:         h.ID,
			Kind:       h.Kind,
			Source:     "fact_vector",
			Rank:       i + 1,
			Score:      h.Score,
			Content:    h.Statement,
			Confidence: h.Confidence,
			ValidFrom:  h.ValidFrom,
			ValidTo:    h.ValidTo,
			Provenance: h.SourceEventIDs,
			Vector:     h.Vector,
			Tags:       h.Tags,
		})
	}
	return out, nil
}

// graphCandidates is the entity-graph source: two-level spreading activation
// from entities named in the query, through fact_entities, which accepting a
// candidate fills from its subject and object.
func (r *Retriever) graphCandidates(ctx context.Context, scope domain.Scope, q domain.Query) ([]Candidate, error) {
	hits, err := r.Store.RecallFactsGraph(ctx, scope, q)
	if err != nil {
		return nil, err
	}
	out := make([]Candidate, 0, len(hits))
	for i, h := range hits {
		out = append(out, Candidate{
			ID:         h.ID,
			Kind:       h.Kind,
			Source:     "fact_graph",
			Rank:       i + 1,
			Score:      h.Score,
			Content:    h.Statement,
			Confidence: h.Confidence,
			ValidFrom:  h.ValidFrom,
			ValidTo:    h.ValidTo,
			Provenance: h.SourceEventIDs,
			Vector:     h.Vector,
			Tags:       h.Tags,
		})
	}
	return out, nil
}

// queryVector embeds the query under a short deadline. It never returns an
// error: a model failure is a degrade code, not a failed recall.
func (r *Retriever) queryVector(ctx context.Context, text string) ([]float32, string) {
	if r.Embedder == nil {
		return nil, llm.CodeNoEmbedding
	}
	ectx, cancel := context.WithTimeout(ctx, r.embedDeadline())
	defer cancel()

	vecs, err := r.Embedder.Embed(ectx, llm.KindQuery, []string{text})
	if err != nil {
		switch {
		case llm.IsCode(err, llm.CodeDimMismatch):
			return nil, llm.CodeDimMismatch
		case llm.IsCode(err, llm.CodeTimeout):
			return nil, llm.CodeTimeout
		default:
			return nil, llm.CodeUnavailable
		}
	}
	if len(vecs) == 0 || len(vecs[0]) == 0 {
		return nil, llm.CodeNoEmbedding
	}
	vec := vecs[0]
	if meta, err := r.Store.IndexMeta(ctx); err == nil && meta.Dim > 0 && len(vec) != meta.Dim {
		return nil, llm.CodeDimMismatch
	}
	return vec, ""
}

// widen reports whether the all-terms query returned too few rows to fill the
// final page. A question whose words are all in the query but split across an
// old and a new statement would otherwise only ever return the stale row.
func widen(q domain.Query, want, got int) bool {
	if q.Any || len(fts.Terms(q.Text)) < 2 {
		return false
	}
	if want <= 0 {
		want = 1
	}
	return got < want
}

// mergeFacts keeps the all-terms hits in rank order and appends any-term hits
// that are not already present, bounded by limit.
func mergeFacts(primary, extra []domain.FactHit, limit int) []domain.FactHit {
	seen := make(map[string]bool, len(primary))
	out := append([]domain.FactHit(nil), primary...)
	for _, h := range primary {
		seen[h.ID] = true
	}
	for _, h := range extra {
		if seen[h.ID] {
			continue
		}
		if limit > 0 && len(out) >= limit {
			break
		}
		seen[h.ID] = true
		out = append(out, h)
	}
	return out
}

// mergeEvents is mergeFacts for the journal source.
func mergeEvents(primary, extra []domain.EventHit, limit int) []domain.EventHit {
	seen := make(map[string]bool, len(primary))
	out := append([]domain.EventHit(nil), primary...)
	for _, h := range primary {
		seen[h.ID] = true
	}
	for _, h := range extra {
		if seen[h.ID] {
			continue
		}
		if limit > 0 && len(out) >= limit {
			break
		}
		seen[h.ID] = true
		out = append(out, h)
	}
	return out
}
