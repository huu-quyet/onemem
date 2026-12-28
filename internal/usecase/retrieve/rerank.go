package retrieve

import (
	"context"
	"slices"
	"sort"

	"github.com/huu-quyet/onemem/internal/domain/fts"
	"github.com/huu-quyet/onemem/internal/domain/policy"
)

// DegradedRerankDisabled is the response degrade code for a rerank stage that
// should have run and did not: no profile configured, a model error, a timeout
// or a malformed score list. The result is always the unreranked RRF order.
const DegradedRerankDisabled = "rerank_disabled"

// rerank reorders the fused candidates with one cross-encoder call. It never
// retries and never fails the recall: any error, timeout or unexpected score
// count returns the fused MMR order and DegradedRerankDisabled. An empty
// candidate list is not a degradation: there is nothing to order, so no model
// is called and no code is reported.
func (r *Retriever) rerank(ctx context.Context, query string, fused []Candidate, rp policy.RerankPolicy, lambda float64, topK int, sessionID string) ([]Candidate, string) {
	fallback := func() []Candidate { return diversify(fused, topK, lambda, sessionID) }
	if len(fused) == 0 {
		return fallback(), ""
	}
	if r.Reranker == nil {
		return fallback(), DegradedRerankDisabled
	}

	in := rp.In()
	if in > len(fused) {
		in = len(fused)
	}
	cands := MMR(fused, in, lambda)
	// The reranker scores a bounded excerpt of each candidate: its cost grows
	// with the tokens of every (query, document) pair, and one oversized turn
	// can exceed the server's batch and fail the whole call. Items keep their
	// full content.
	terms := fts.Terms(query)
	docs := make([]string, len(cands))
	for i := range cands {
		docs[i] = rerankExcerpt(cands[i].Content, terms, rp.DocChars())
	}

	// The deadline covers the transport; the reranker client must not retry, so
	// one slow call costs at most timeout_ms before the request continues.
	rctx, cancel := context.WithTimeout(ctx, rp.Timeout())
	defer cancel()
	scores, err := r.Reranker.Rerank(rctx, query, docs)
	if err != nil || len(scores) != len(docs) {
		return fallback(), DegradedRerankDisabled
	}

	order := make([]int, len(cands))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool {
		return scores[order[i]] > scores[order[j]]
	})

	ranked := make([]Candidate, 0, len(order))
	for _, idx := range order {
		ranked = append(ranked, cands[idx])
	}
	// The scores know nothing of the caller, so its own turns move down here,
	// before the page is cut.
	others, own := splitOwnTurns(ranked, sessionID)
	if len(own) > 0 {
		// What the reranker did not see still comes before them.
		scored := make(map[string]bool, len(cands))
		for _, c := range cands {
			scored[c.ID] = true
		}
		unseen := slices.DeleteFunc(slices.Clone(fused), func(c Candidate) bool { return scored[c.ID] })
		unseen, _ = splitOwnTurns(unseen, sessionID)
		others = append(others, MMR(unseen, topK, lambda)...)
	}
	ranked = append(others, own...)
	return ranked[:min(rp.Out(), topK, len(ranked))], ""
}
