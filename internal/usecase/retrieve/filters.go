package retrieve

import (
	"slices"
	"strings"
	"time"
)

// FilterTemporal enforces the default current-view contract (valid_to IS NULL
// and tx_to IS NULL) or, given valid_at, the as-of window. Sources already
// filter in SQL; re-applying here keeps a future source from bypassing it.
func FilterTemporal(cands []Candidate, at *time.Time) []Candidate {
	out := cands[:0]
	for _, c := range cands {
		if at == nil {
			if c.ValidTo != nil {
				continue
			}
			out = append(out, c)
			continue
		}
		// An as-of query is about the temporal fact graph. Journal hits carry
		// no validity window, so they cannot answer it.
		if c.ValidFrom.IsZero() {
			continue
		}
		if c.ValidFrom.After(*at) {
			continue
		}
		if c.ValidTo != nil && !c.ValidTo.After(*at) {
			continue
		}
		out = append(out, c)
	}
	return out
}

// FilterKinds drops candidates whose kind was not requested. An empty list
// means every kind.
func FilterKinds(cands []Candidate, kinds []string) []Candidate {
	if len(kinds) == 0 {
		return cands
	}
	out := cands[:0]
	for _, c := range cands {
		if slices.Contains(kinds, c.Kind) {
			out = append(out, c)
		}
	}
	return out
}

// FilterTags keeps facts that carry every requested tag. A tagged query is a
// narrowing filter, so it also drops untagged journal hits, which cannot carry
// tags at all.
func FilterTags(cands []Candidate, tags []string) []Candidate {
	if len(tags) == 0 {
		return cands
	}
	out := cands[:0]
	for _, c := range cands {
		if hasAllTags(c.Tags, tags) {
			out = append(out, c)
		}
	}
	return out
}

func hasAllTags(have, want []string) bool {
	if len(have) == 0 {
		return false
	}
	set := make(map[string]bool, len(have))
	for _, t := range have {
		set[strings.ToLower(t)] = true
	}
	for _, t := range want {
		if !set[strings.ToLower(t)] {
			return false
		}
	}
	return true
}
