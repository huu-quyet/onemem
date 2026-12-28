package retrieve

import (
	"slices"
	"strings"
)

// dropRestated removes a journal hit that says exactly what a recalled fact says
// when the fact was written from it, as a note is. The fact takes the better
// place of the two. A turn that says more than its fact stays. cands is ordered
// best first.
func dropRestated(cands []Candidate) []Candidate {
	facts := map[string]int{}
	for i, c := range cands {
		if fromJournal(c) || c.Kind == KindDecision || c.Kind == KindLesson {
			continue
		}
		for _, id := range c.Provenance {
			key := id + "\x00" + foldSpace(c.Content)
			if _, ok := facts[key]; !ok {
				facts[key] = i
			}
		}
	}
	if len(facts) == 0 {
		return cands
	}
	out := make([]Candidate, 0, len(cands))
	placed := map[int]bool{}
	for i, c := range cands {
		if placed[i] {
			continue
		}
		if fromJournal(c) {
			if at, ok := facts[c.ID+"\x00"+foldSpace(c.Content)]; ok {
				if at < i || placed[at] {
					continue
				}
				placed[at] = true
				fact := cands[at]
				fact.Fused = c.Fused
				c = fact
			}
		}
		out = append(out, c)
	}
	return out
}

// fromJournal reports whether c is a raw turn. A turn that other lists ranked
// too, such as the temporal one, names all of them in Source.
func fromJournal(c Candidate) bool {
	return slices.Contains(strings.Split(c.Source, "+"), SourceJournal)
}

func foldSpace(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }
