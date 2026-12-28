package retrieve

import (
	"sort"
	"strings"
)

// fuseStores fuses in two steps: the sources of one store first, then one
// ranking per store. A fact can be found by words, by meaning and through the
// graph, while a raw turn has one source; in a flat fusion any fact two sources
// agree on outranks the best turn, however weak the match, and the turns never
// reach the page. Here every store has one vote. again holds lists that rank
// candidates of any store a second time, such as the temporal one.
//
// At an equal score the candidate more of its own sources agree on comes first.
func fuseStores(k int, stores [][][]Candidate, again ...[]Candidate) []Candidate {
	lists := make([][]Candidate, 0, len(stores)+len(again))
	within := map[string]float64{}
	sources := map[string]string{}
	for _, store := range stores {
		ranked := Fuse(k, store...)
		if len(ranked) == 0 {
			continue
		}
		for _, c := range ranked {
			within[c.ID], sources[c.ID] = c.Fused, c.Source
		}
		lists = append(lists, ranked)
	}
	for _, l := range again {
		if len(l) == 0 {
			continue
		}
		lists = append(lists, l)
		for _, c := range l {
			sources[c.ID] = strings.TrimPrefix(sources[c.ID]+"+"+c.Source, "+")
		}
	}
	out := Fuse(k, lists...)
	for i := range out {
		out[i].Source = sources[out[i].ID]
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Fused != out[j].Fused {
			return out[i].Fused > out[j].Fused
		}
		return within[out[i].ID] > within[out[j].ID]
	})
	return out
}

// splitOwnTurns parts the turns of the caller's session from everything else,
// keeping the order of both. No session means nothing is its own.
func splitOwnTurns(cands []Candidate, sessionID string) (others, own []Candidate) {
	for _, c := range cands {
		if sessionID != "" && c.SessionID == sessionID && fromJournal(c) {
			own = append(own, c)
		} else {
			others = append(others, c)
		}
	}
	return others, own
}

// diversify picks the page with MMR. The turns of the caller's session fill only
// the places that nothing else takes: its history already carries them.
func diversify(fused []Candidate, topK int, lambda float64, sessionID string) []Candidate {
	others, own := splitOwnTurns(fused, sessionID)
	picked := MMR(others, topK, lambda)
	return append(picked, MMR(own, topK-len(picked), lambda)...)
}

// currentSessionLast ranks the turns of the caller's own session after all
// others: its history already carries them.
func currentSessionLast(turns []Candidate, sessionID string) []Candidate {
	if sessionID == "" {
		return turns
	}
	sort.SliceStable(turns, func(i, j int) bool {
		return turns[i].SessionID != sessionID && turns[j].SessionID == sessionID
	})
	return turns
}
