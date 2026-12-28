package retrieve

import (
	"fmt"
	"math"
	"math/rand"
	"strings"
	"testing"
)

// naiveMMR is the original O(k²·n) formulation. MMR must pick exactly the same
// candidates in the same order, since callers and the rerank fallback rely on it.
func naiveMMR(cands []Candidate, k int, lambda float64) []Candidate {
	if k <= 0 || len(cands) == 0 {
		return nil
	}
	if lambda < 0 || lambda > 1 {
		lambda = 0.7
	}
	if k > len(cands) {
		k = len(cands)
	}
	similarity := func(a, b Candidate) float64 {
		if len(a.Vector) > 0 && len(a.Vector) == len(b.Vector) {
			return cosine(a.Vector, b.Vector)
		}
		return jaccard(a.Content, b.Content)
	}
	rel := relevances(cands)
	selected := make([]Candidate, 0, k)
	taken := make([]bool, len(cands))
	for len(selected) < k {
		best, bestScore := -1, math.Inf(-1)
		for i := range cands {
			if taken[i] {
				continue
			}
			penalty := 0.0
			for j := range selected {
				if s := similarity(cands[i], selected[j]); s > penalty {
					penalty = s
				}
			}
			score := lambda*rel[i] - (1-lambda)*penalty
			if score > bestScore {
				best, bestScore = i, score
			}
		}
		if best < 0 {
			break
		}
		taken[best] = true
		selected = append(selected, cands[best])
	}
	return selected
}

var mmrWords = strings.Fields("alpha beta gamma delta postgres pgvector storage index recall memory fact event session agent release build vet test")

func randomCandidates(rng *rand.Rand, n int, withVectors bool) []Candidate {
	out := make([]Candidate, n)
	for i := range out {
		words := make([]string, 3+rng.Intn(6))
		for w := range words {
			words[w] = mmrWords[rng.Intn(len(mmrWords))]
		}
		c := Candidate{ID: fmt.Sprintf("c%03d", i), Content: strings.Join(words, " "), Fused: rng.Float64() / 10}
		// A mixed set (some candidates without a vector) exercises both branches.
		if withVectors && rng.Intn(4) != 0 {
			c.Vector = []float32{rng.Float32(), rng.Float32(), rng.Float32(), rng.Float32()}
		}
		out[i] = c
	}
	return out
}

func TestMMRMatchesNaiveReference(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	for _, vectors := range []bool{false, true} {
		for trial := 0; trial < 200; trial++ {
			cands := randomCandidates(rng, 1+rng.Intn(60), vectors)
			k := 1 + rng.Intn(12)
			lambda := rng.Float64()
			got, want := MMR(cands, k, lambda), naiveMMR(cands, k, lambda)
			if g, w := strings.Join(ids(got), ","), strings.Join(ids(want), ","); g != w {
				t.Fatalf("vectors=%v trial %d (n=%d k=%d λ=%.2f):\n got  %s\n want %s", vectors, trial, len(cands), k, lambda, g, w)
			}
		}
	}
}

// BenchmarkMMR uses the production shape: ~100 fused candidates, top 8.
func BenchmarkMMR(b *testing.B) {
	cands := randomCandidates(rand.New(rand.NewSource(1)), 100, false)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		MMR(cands, 8, 0.7)
	}
}

func BenchmarkMMRNaive(b *testing.B) {
	cands := randomCandidates(rand.New(rand.NewSource(1)), 100, false)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		naiveMMR(cands, 8, 0.7)
	}
}
