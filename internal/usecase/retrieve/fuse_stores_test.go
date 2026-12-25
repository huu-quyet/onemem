package retrieve

import (
	"slices"
	"testing"
)

func TestEveryStoreHasOneVote(t *testing.T) {
	facts := [][]Candidate{
		{cand("f1", "fact_fts"), cand("f2", "fact_fts"), cand("f3", "fact_fts")},
		{cand("f3", "fact_vector"), cand("f1", "fact_vector"), cand("f2", "fact_vector")},
		{cand("f2", "fact_graph"), cand("f1", "fact_graph")},
	}
	turns := [][]Candidate{{cand("t1", SourceJournal), cand("t2", SourceJournal)}}

	got := fuseStores(60, [][][]Candidate{facts, turns, nil})
	if want := []string{"f1", "t1", "f2", "t2", "f3"}; !slices.Equal(ids(got), want) {
		t.Fatalf("order = %v, want %v", ids(got), want)
	}
	if got[0].Source != "fact_fts+fact_vector+fact_graph" {
		t.Fatalf("sources = %q", got[0].Source)
	}

	// A list over every store is a second vote for what it holds.
	got = fuseStores(60, [][][]Candidate{facts, turns}, []Candidate{cand("t2", "temporal")})
	if got[0].ID != "t2" || got[0].Source != SourceJournal+"+temporal" {
		t.Fatalf("first = %s from %q, want t2", got[0].ID, got[0].Source)
	}
}

func TestTurnsOfTheCurrentSessionRankLast(t *testing.T) {
	in := func(session string) func(*Candidate) { return func(c *Candidate) { c.SessionID = session } }
	turns := []Candidate{cand("a", SourceJournal, in("now")), cand("b", SourceJournal, in("old")), cand("c", SourceJournal, in("now")), cand("d", SourceJournal, in("older"))}
	if got := ids(currentSessionLast(slices.Clone(turns), "now")); !slices.Equal(got, []string{"b", "d", "a", "c"}) {
		t.Fatalf("order = %v", got)
	}
	if got := ids(currentSessionLast(slices.Clone(turns), "")); !slices.Equal(got, []string{"a", "b", "c", "d"}) {
		t.Fatalf("order without a session = %v", got)
	}
}
