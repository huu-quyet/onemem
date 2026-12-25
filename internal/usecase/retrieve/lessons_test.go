package retrieve

import (
	"slices"
	"testing"
)

func TestPreferLessons(t *testing.T) {
	cands := []Candidate{
		{ID: "fact", Kind: "fact", Provenance: []string{"e1"}, Fused: 0.9},
		{ID: "decision", Kind: KindDecision, Provenance: []string{"e2"}, Fused: 0.8},
		{ID: "merged", Kind: "fact", Provenance: []string{"e1", "e3"}, Fused: 0.7},
		{ID: "lesson1", Kind: KindLesson, Provenance: []string{"e1"}, Fused: 0.6},
		{ID: "lesson2", Kind: KindLesson, Provenance: []string{"e2"}, Fused: 0.5},
		{ID: "journal", Kind: "event", Provenance: []string{"e1"}, Fused: 0.4},
	}
	got := preferLessons(cands)
	var ids []string
	for _, c := range got {
		ids = append(ids, c.ID)
	}
	if want := []string{"lesson1", "decision", "merged", "lesson2"}; !slices.Equal(ids, want) {
		t.Fatalf("got %v, want %v", ids, want)
	}
	if got[0].Fused != 0.9 {
		t.Errorf("the lesson ranks at %v, want the place of its fact", got[0].Fused)
	}
}
