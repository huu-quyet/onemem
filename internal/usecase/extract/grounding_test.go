package extract

import (
	"slices"
	"testing"
)

func groundingWindow() Window {
	return Window{Turns: []Turn{
		{EventID: "e1", Role: "user", Content: "Hi! I moved to Đà Nẵng last spring."},
		{EventID: "e2", Role: "assistant", Content: "Nice. Anything else?"},
		{EventID: "e3", Role: "user", Content: "My editor is Helix, by the way."},
	}}
}

func TestGroundingAcceptsQuotesAndObjects(t *testing.T) {
	cands := []Candidate{
		// Exact quote in the cited turn, modulo case and punctuation.
		{Statement: "The user lives in Đà Nẵng.", Evidence: "moved to đà nẵng", SourceEventIDs: []string{"e1"}},
		// Quote found, but in another turn: provenance is re-pointed.
		{Statement: "The user's editor is Helix.", Evidence: "My editor is Helix", SourceEventIDs: []string{"e1"}},
		// No quote: the object value backs it.
		{Statement: "Editor: Helix.", Object: "Helix", SourceEventIDs: []string{"e3"}},
	}
	groundCandidates(cands, groundingWindow())
	for i, c := range cands {
		if c.Grounding != GroundingGrounded {
			t.Fatalf("candidate %d not grounded: %+v", i, c)
		}
	}
	if !slices.Equal(cands[1].SourceEventIDs, []string{"e3"}) {
		t.Fatalf("provenance not re-pointed at the quoting turn: %v", cands[1].SourceEventIDs)
	}
	if cands[0].GroundingReason != GroundReasonQuote || cands[2].GroundingReason != GroundReasonObject {
		t.Fatalf("unexpected reasons: %q %q", cands[0].GroundingReason, cands[2].GroundingReason)
	}
}

func TestGroundingHoldsInventedOrBareClaims(t *testing.T) {
	cands := []Candidate{
		{Statement: "The user lives in Hà Nội.", Evidence: "I live in Hà Nội", SourceEventIDs: []string{"e1"}},
		// Diacritics matter: "Da Nang" is not the quoted "Đà Nẵng".
		{Statement: "The user lives in Da Nang.", Evidence: "moved to Da Nang", SourceEventIDs: []string{"e1"}},
		// One word is not evidence, and no object backs it.
		{Statement: "The user agrees.", Evidence: "Nice", SourceEventIDs: []string{"e2"}},
		// A word fragment is not a phrase match.
		{Statement: "Editor: Hel.", Object: "Hel", SourceEventIDs: []string{"e3"}},
	}
	groundCandidates(cands, groundingWindow())
	want := []string{GroundReasonQuoteNotFound, GroundReasonQuoteNotFound, GroundReasonNoEvidence, GroundReasonNoEvidence}
	for i, c := range cands {
		if c.Grounding != GroundingUngrounded || c.GroundingReason != want[i] {
			t.Fatalf("candidate %d = %s/%s, want ungrounded/%s", i, c.Grounding, c.GroundingReason, want[i])
		}
	}
}

func TestFoldForMatch(t *testing.T) {
	if got := foldForMatch("  Hello,  WORLD!! Đà-Nẵng "); got != "hello world đà nẵng" {
		t.Fatalf("foldForMatch = %q", got)
	}
}
