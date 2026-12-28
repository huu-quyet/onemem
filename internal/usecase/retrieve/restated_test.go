package retrieve

import (
	"slices"
	"testing"
)

func TestDropRestated(t *testing.T) {
	journal := func(id, text string, score float64) Candidate {
		return Candidate{ID: id, Kind: "event", Source: SourceJournal, Content: text, Provenance: []string{id}, Fused: score}
	}
	fact := func(id, source, text string, score float64) Candidate {
		return Candidate{ID: id, Kind: "fact", Source: "fact_fts+fact_vector", Content: text, Provenance: []string{source}, Fused: score}
	}
	// The temporal list is a second source of a turn inside the window.
	timed := func(c Candidate) Candidate { c.Source += "+temporal"; return c }
	for name, tc := range map[string]struct {
		in   []Candidate
		want []string
	}{
		"fact first":                         {[]Candidate{fact("f", "e", "Use pnpm.", 3), journal("e", "use  pnpm.", 2), journal("x", "other", 1)}, []string{"f", "x"}},
		"event first":                        {[]Candidate{journal("e", "Use pnpm.", 3), journal("x", "other", 2), fact("f", "e", "Use pnpm.", 1)}, []string{"f", "x"}},
		"turn says more":                     {[]Candidate{fact("f", "e", "Use pnpm.", 3), journal("e", "Use pnpm. npm broke the lock file.", 2)}, []string{"f", "e"}},
		"same words, no link":                {[]Candidate{fact("f", "other", "Use pnpm.", 3), journal("e", "Use pnpm.", 2)}, []string{"f", "e"}},
		"two facts, one turn":                {[]Candidate{journal("e", "Use pnpm.", 3), fact("g", "e", "npm is out.", 2), fact("f", "e", "Use pnpm.", 1)}, []string{"f", "g"}},
		"the query names a time, fact first": {[]Candidate{fact("f", "e", "Use pnpm.", 3), timed(journal("e", "Use pnpm.", 2))}, []string{"f"}},
		"the query names a time, turn first": {[]Candidate{timed(journal("e", "Use pnpm.", 3)), fact("f", "e", "Use pnpm.", 2)}, []string{"f"}},
		"decision keeps apart": {[]Candidate{{ID: "d", Kind: KindDecision, Source: "decision_fts", Content: "Use pnpm.", Provenance: []string{"e"}, Fused: 3},
			journal("e", "Use pnpm.", 2)}, []string{"d", "e"}},
	} {
		t.Run(name, func(t *testing.T) {
			got := dropRestated(tc.in)
			var ids []string
			for i, c := range got {
				ids = append(ids, c.ID)
				if i > 0 && c.Fused > got[i-1].Fused {
					t.Errorf("not ordered best first: %v", got)
				}
			}
			if !slices.Equal(ids, tc.want) {
				t.Errorf("got %v, want %v", ids, tc.want)
			}
		})
	}
}
