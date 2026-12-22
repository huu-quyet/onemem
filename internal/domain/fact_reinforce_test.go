package domain

import (
	"math"
	"testing"
)

func TestReinforceConfidence(t *testing.T) {
	near := func(a, b float64) bool { return math.Abs(a-b) < 1e-9 }
	if got := ReinforceConfidence(0.7, 0.6, 1, 0.15); !near(got, 0.745) {
		t.Fatalf("one confirmation: %v", got)
	}
	// Same evidence again: no gain.
	if got := ReinforceConfidence(0.7, 0.6, 0, 0.15); got != 0.7 {
		t.Fatalf("re-proposal raised confidence: %v", got)
	}
	// Never below the proposal itself.
	if got := ReinforceConfidence(0.5, 0.9, 0, 0.15); got != 0.9 {
		t.Fatalf("proposal floor: %v", got)
	}
	// Diminishing returns: ten confirmations stay below 1.
	c := 0.5
	for range 10 {
		c = ReinforceConfidence(c, 0, 1, 0.15)
	}
	if c >= 1 || c < 0.9 {
		t.Fatalf("ten confirmations: %v", c)
	}
	// Out-of-range rate falls back to the default.
	if got := ReinforceConfidence(0.7, 0, 1, 7); !near(got, 0.745) {
		t.Fatalf("default rate: %v", got)
	}
	if n := NewEvidence([]string{"a", "b"}, []string{"b", "c", "c"}); n != 1 {
		t.Fatalf("NewEvidence = %d", n)
	}
}
