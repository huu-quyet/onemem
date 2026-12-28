package retrieve

import (
	"context"
	"slices"
	"strings"

	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/domain/policy"
)

// Found is what the sources returned for one query. It can be ranked for more
// than one session: Rank reads no store and asks the reranker only once. It is
// not safe for concurrent use.
type Found struct {
	retriever Retriever
	query     Query
	policy    policy.Policy
	topK      int
	// window is the time the query names, nil when it names none.
	window                                                            *TimeRange
	facts, vectors, graph, turns, decisions, decisionVectors, lessons []Candidate
	degraded                                                          []string
	transient                                                         bool
}

// Rank orders what was found for a caller in the given session; empty treats
// every session alike.
func (f *Found) Rank(ctx context.Context, sessionID string) Result {
	res := Result{Degraded: slices.Clone(f.degraded), Transient: f.transient}
	fused := f.fuse(sessionID)
	lambda := f.policy.Retrieval.MMRLambda
	var picked []Candidate
	if rp := f.policy.Retrieval.Rerank; rp == nil || !rp.Enabled {
		picked = diversify(fused, f.topK, lambda, sessionID)
	} else {
		// The reranker chooses from the order no session has touched, so every
		// ranking sends it the same documents.
		neutral := fused
		if sessionID != "" {
			neutral = f.fuse("")
		}
		var code string
		picked, code = f.retriever.rerank(ctx, f.query.Text, neutral, *rp, lambda, f.topK, sessionID)
		if code != "" {
			picked = diversify(fused, f.topK, lambda, sessionID)
			res.Degraded = append(res.Degraded, code)
			res.Transient = res.Transient || f.retriever.Reranker != nil
		}
	}

	res.Items = make([]Item, 0, len(picked))
	for _, c := range picked {
		res.Items = append(res.Items, Item{
			ID:         c.ID,
			Kind:       c.Kind,
			Content:    c.Content,
			Score:      c.Fused,
			Confidence: c.Confidence,
			ValidFrom:  candidateTime(c),
			ValidTo:    c.ValidTo,
			Provenance: c.Provenance,
			SessionID:  c.SessionID,
			Sources:    strings.Split(c.Source, "+"),
			Status:     c.Status,
		})
	}
	return res
}

// fuse merges the lists into one, with the session's turns ranked after the
// other turns.
func (f *Found) fuse(sessionID string) []Candidate {
	turns := currentSessionLast(slices.Clone(f.turns), sessionID)
	stores := [][][]Candidate{
		{f.facts, f.vectors, f.graph}, {turns}, {f.decisions, f.decisionVectors}, {f.lessons},
	}
	var temporal []Candidate
	if f.window != nil {
		temporal = temporalCandidates(*f.window, slices.Concat(stores...)...)
	}
	fused := fuseStores(f.policy.Retrieval.RRFK, stores, temporal)
	fused = FilterTemporal(fused, f.query.ValidAt)
	kinds := f.query.Kinds
	if len(kinds) > 0 {
		kinds = slices.Clone(kinds)
		if f.query.Decisions {
			kinds = append(kinds, KindDecision)
		}
		if f.query.Lessons {
			kinds = append(kinds, KindLesson)
		}
	}
	fused = FilterKinds(fused, kinds)
	fused = FilterTags(fused, f.query.Tags)
	return dropRestated(preferLessons(fused))
}

// onceReranker asks the model once for one query and set of documents. A
// failure is kept too, so a slow model costs one timeout.
type onceReranker struct {
	llm.Reranker
	asked  bool
	query  string
	docs   []string
	scores []float64
	err    error
}

func (o *onceReranker) Rerank(ctx context.Context, query string, docs []string) ([]float64, error) {
	if !o.asked || query != o.query || !slices.Equal(docs, o.docs) {
		o.scores, o.err = o.Reranker.Rerank(ctx, query, docs)
		o.asked, o.query, o.docs = true, query, slices.Clone(docs)
	}
	return o.scores, o.err
}
