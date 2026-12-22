package retrieve

import (
	"testing"
	"time"
)

func TestTemporalSourceBoostsTheNamedWindow(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	window, ok := ParseTimeRange("what did we decide yesterday", now)
	if !ok {
		t.Fatal("no window")
	}
	yesterday := now.AddDate(0, 0, -1)
	lexical := []Candidate{
		{ID: "old", Source: "fact_fts", ValidFrom: now.AddDate(0, -2, 0)},
		{ID: "fact-y", Source: "fact_fts", ValidFrom: yesterday},
	}
	events := []Candidate{
		{ID: "ev-old", Source: "event_fts", At: now.AddDate(0, 0, -9)},
		{ID: "ev-y", Source: "event_fts", At: yesterday.Add(time.Hour)},
	}
	tl := temporalCandidates(window, lexical, events)
	if len(tl) != 2 || tl[0].ID != "fact-y" || tl[1].ID != "ev-y" || tl[0].Source != "temporal" || tl[0].Rank != 1 {
		t.Fatalf("temporal list = %+v", tl)
	}
	fused := Fuse(60, lexical, events, tl)
	// Without the temporal list "old" and "ev-old" would lead (rank 1 in their
	// lists); with it the in-window items win, and nothing is filtered out.
	if fused[0].ID != "fact-y" && fused[0].ID != "ev-y" {
		t.Fatalf("in-window item not first: %s", fused[0].ID)
	}
	if len(fused) != 4 {
		t.Fatalf("temporal source filtered candidates: %d left", len(fused))
	}
}
