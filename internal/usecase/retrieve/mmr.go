package retrieve

import (
	"math"
	"strings"
	"unicode/utf8"
)

// Maximal marginal relevance picks results that are relevant to the query but
// unlike the ones already picked, so a recall of eight near-duplicate facts
// still covers eight different memories.
//
// similarity uses the stored vectors when both candidates have one, and falls
// back to Jaccard over normalized content tokens when they do not (no
// embedding model configured, or a mixed candidate set).
func MMR(cands []Candidate, k int, lambda float64) []Candidate {
	if k <= 0 || len(cands) == 0 {
		return nil
	}
	if lambda < 0 || lambda > 1 {
		lambda = 0.7
	}
	if k > len(cands) {
		k = len(cands)
	}
	selected := make([]Candidate, 0, k)
	taken := make([]bool, len(cands))
	// penalty[i] is the highest similarity between candidate i and anything
	// picked so far. A round only has to compare against the pick it just added,
	// which makes the loop O(k·n) similarity calls instead of O(k²·n).
	penalty := make([]float64, len(cands))
	sims := newSimilarityCache(cands)
	rel := relevances(cands)
	last := -1
	for len(selected) < k {
		if last >= 0 {
			for i := range cands {
				if taken[i] {
					continue
				}
				if s := sims.between(i, last); s > penalty[i] {
					penalty[i] = s
				}
			}
		}
		best, bestScore := -1, math.Inf(-1)
		for i := range cands {
			if taken[i] {
				continue
			}
			score := lambda*rel[i] - (1-lambda)*penalty[i]
			if score > bestScore {
				best, bestScore = i, score
			}
		}
		if best < 0 {
			break
		}
		taken[best] = true
		selected = append(selected, cands[best])
		last = best
	}
	return selected
}

// similarityCache evaluates similarity between two candidates of one MMR call.
// Token sets are built on first use and kept, because the Jaccard fallback
// otherwise re-tokenizes both texts for every pair.
type similarityCache struct {
	cands  []Candidate
	tokens []map[string]bool
}

func newSimilarityCache(cands []Candidate) *similarityCache {
	return &similarityCache{cands: cands, tokens: make([]map[string]bool, len(cands))}
}

func (s *similarityCache) between(i, j int) float64 {
	a, b := s.cands[i], s.cands[j]
	if len(a.Vector) > 0 && len(a.Vector) == len(b.Vector) {
		return cosine(a.Vector, b.Vector)
	}
	return jaccardSets(s.set(i), s.set(j))
}

func (s *similarityCache) set(i int) map[string]bool {
	if s.tokens[i] == nil {
		s.tokens[i] = tokenSet(s.cands[i].Content)
	}
	return s.tokens[i]
}

// relevances puts the fused scores on the scale of a cosine similarity: the best
// candidate is 1. A raw RRF score is at most a few hundredths, so without this
// the similarity penalty decides almost alone and λ means nothing.
func relevances(cands []Candidate) []float64 {
	top := 0.0
	for _, c := range cands {
		top = math.Max(top, c.Fused)
	}
	out := make([]float64, len(cands))
	for i, c := range cands {
		if top > 0 {
			out[i] = c.Fused / top
		} else {
			out[i] = c.Score
		}
	}
	return out
}

func cosine(a, b []float32) float64 {
	var dot, na, nb float64
	for i := range a {
		x, y := float64(a[i]), float64(b[i])
		dot += x * y
		na += x * x
		nb += y * y
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

// jaccard compares token sets, which is the documented fallback when vectors
// are absent.
func jaccard(a, b string) float64 {
	return jaccardSets(tokenSet(a), tokenSet(b))
}

func jaccardSets(sa, sb map[string]bool) float64 {
	if len(sa) == 0 || len(sb) == 0 {
		return 0
	}
	inter := 0
	for t := range sa {
		if sb[t] {
			inter++
		}
	}
	union := len(sa) + len(sb) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

func tokenSet(s string) map[string]bool {
	out := map[string]bool{}
	for _, f := range strings.Fields(strings.ToLower(s)) {
		f = strings.Trim(f, ".,;:!?()[]{}\"'`“”‘’")
		if utf8.RuneCountInString(f) >= 2 {
			out[f] = true
		}
	}
	return out
}
