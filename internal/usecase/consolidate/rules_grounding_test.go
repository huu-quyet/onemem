package consolidate

import (
	"testing"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/usecase/extract"
)

func TestDecideHoldsUngroundedCandidates(t *testing.T) {
	r := Rules{AutoAccept: true, MinConfidence: 0.5}
	mk := func(grounding, reason string) domain.Candidate {
		payload, err := EncodePayload(extract.Candidate{Statement: "s", Grounding: grounding, GroundingReason: reason})
		if err != nil {
			t.Fatal(err)
		}
		return domain.Candidate{Kind: extract.KindFact, Confidence: 0.95, DedupeKey: "k", SourceEventIDs: []string{"e"}, Payload: payload}
	}
	if a, why := r.Decide(mk(extract.GroundingUngrounded, extract.GroundReasonQuoteNotFound)); a != ActionHold || why != "ungrounded_quote_not_found" {
		t.Fatalf("ungrounded: %s %s", a, why)
	}
	if a, _ := r.Decide(mk(extract.GroundingGrounded, extract.GroundReasonQuote)); a != ActionAccept {
		t.Fatalf("grounded candidate was not accepted: %s", a)
	}
	// Written before extract-v3: no grounding field, judged as before.
	if a, _ := r.Decide(mk("", "")); a != ActionAccept {
		t.Fatalf("legacy candidate was not accepted: %s", a)
	}
}
