package retrieve

import (
	"sort"
	"strings"
	"time"
)

// Candidate is one retrieval hit from a single source, before fusion. Rank is
// 1-based within that source and only its relative order matters.
type Candidate struct {
	ID         string
	Kind       string
	Source     string
	Rank       int
	Score      float64
	Content    string
	Confidence float64
	ValidFrom  time.Time
	ValidTo    *time.Time
	Provenance []string
	SessionID  string
	Vector     []float32
	Tags       []string
	// At is when a journal hit happened; facts use ValidFrom instead. The
	// temporal source reads it.
	At time.Time
	// Status is the register status of a decision.
	Status string
	// Fused is the reciprocal-rank score filled in by Fuse.
	Fused float64
}

// tieBefore orders two candidates of equal score: the newer one first, then by
// what they say. The id is random, so it comes last: with it, the same memories
// would be ranked differently in another database.
func tieBefore(a, b Candidate) bool {
	if ta, tb := candidateTime(a), candidateTime(b); !ta.Equal(tb) {
		return ta.After(tb)
	}
	if a.Content != b.Content {
		return a.Content < b.Content
	}
	return a.ID < b.ID
}

// Fuse merges per-source rankings with reciprocal rank fusion:
// score(d) = sum over sources of 1/(k + rank(d)). A document that several
// sources agree on outranks one that a single source ranked first, which is the
// point of fusing instead of concatenating.
func Fuse(k int, lists ...[]Candidate) []Candidate {
	if k < 1 {
		k = 60
	}
	type entry struct {
		cand    Candidate
		score   float64
		sources []string
	}
	byID := map[string]*entry{}
	order := make([]string, 0, 64)
	for _, list := range lists {
		for i := range list {
			c := list[i]
			if c.ID == "" {
				continue
			}
			e, ok := byID[c.ID]
			if !ok {
				c.Rank = i + 1
				e = &entry{cand: c}
				byID[c.ID] = e
				order = append(order, c.ID)
			} else if c.Score > e.cand.Score {
				// Keep the richer payload but preserve the first rank.
				rank := e.cand.Rank
				e.cand = c
				e.cand.Rank = rank
			}
			e.score += 1 / float64(k+i+1)
			e.sources = append(e.sources, c.Source)
		}
	}
	out := make([]Candidate, 0, len(order))
	for _, id := range order {
		e := byID[id]
		c := e.cand
		c.Fused = e.score
		c.Source = strings.Join(e.sources, "+")
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Fused != out[j].Fused {
			return out[i].Fused > out[j].Fused
		}
		return tieBefore(out[i], out[j])
	})
	return out
}
