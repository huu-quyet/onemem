package domain

// DefaultReinforceRate is the share of the remaining doubt that one new piece
// of evidence removes when a candidate restates a live fact. 0.15 lifts a 0.7
// fact to 0.745, close to the fixed +0.05 used before it was a policy value.
const DefaultReinforceRate = 0.15

// ReinforceConfidence is the confidence of a live fact after a candidate
// restated it. Evidence that is new (source events the fact did not cite yet)
// moves it toward 1 with diminishing returns:
//
//	c' = c + rate * (1 - c)
//
// so repeated confirmation approaches certainty without reaching it in one
// step, the way Hindsight updates opinion confidence. A re-proposal from the
// same events adds nothing: extracting one conversation twice is not two
// confirmations. The result is never below the proposal's own confidence.
func ReinforceConfidence(existing, proposed float64, newEvidence int, rate float64) float64 {
	if rate <= 0 || rate > 1 {
		rate = DefaultReinforceRate
	}
	c := existing
	if newEvidence > 0 {
		c = existing + rate*(1-existing)
	}
	if proposed > c {
		c = proposed
	}
	if c > 1 {
		c = 1
	}
	if c < 0 {
		c = 0
	}
	return c
}

// NewEvidence counts the ids in proposed that existing does not hold.
func NewEvidence(existing, proposed []string) int {
	have := make(map[string]struct{}, len(existing))
	for _, id := range existing {
		have[id] = struct{}{}
	}
	n := 0
	for _, id := range proposed {
		if _, ok := have[id]; !ok {
			have[id] = struct{}{}
			n++
		}
	}
	return n
}
