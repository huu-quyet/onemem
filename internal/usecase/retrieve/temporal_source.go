package retrieve

import (
	"sort"
	"time"
)

// temporalCandidates is the temporal source: when the query names a window
// ("hôm qua", "last week", "in March"), every candidate the other sources found
// whose time falls in it is ranked again, in the order of its best rank
// elsewhere, and enters fusion as one more list. It boosts the window instead
// of filtering to it, so a query whose answer was stated outside the window,
// or whose time words were incidental, still gets its lexical hits.
//
// A fact's time is its valid_from; a journal hit's is the event timestamp.
func temporalCandidates(window TimeRange, lists ...[]Candidate) []Candidate {
	type seen struct {
		cand Candidate
		best int
	}
	byID := map[string]*seen{}
	var order []string
	for _, list := range lists {
		for i, c := range list {
			if c.ID == "" || !window.Contains(candidateTime(c)) {
				continue
			}
			if s, ok := byID[c.ID]; ok {
				if i < s.best {
					s.best = i
				}
				continue
			}
			byID[c.ID] = &seen{cand: c, best: i}
			order = append(order, c.ID)
		}
	}
	out := make([]Candidate, 0, len(order))
	for _, id := range order {
		c := byID[id].cand
		c.Source = "temporal"
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool { return byID[out[i].ID].best < byID[out[j].ID].best })
	for i := range out {
		out[i].Rank = i + 1
	}
	return out
}

func candidateTime(c Candidate) time.Time {
	if !c.At.IsZero() {
		return c.At
	}
	return c.ValidFrom
}
