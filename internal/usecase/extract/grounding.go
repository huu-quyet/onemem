package extract

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Grounding: a model proposal is kept as a candidate either way, but only a
// grounded one may be accepted without a human. A proposal is grounded when the
// words it quotes as evidence occur in a turn of the window (after case and
// punctuation folding), or, without a quote, when its object value does. This
// is the quote gate of extractors such as ontology-anything, applied as a
// review gate rather than a drop: a paraphrase the gate cannot verify waits for
// review instead of being lost.

// Grounding status stored on the candidate payload.
const (
	GroundingGrounded   = "grounded"
	GroundingUngrounded = "ungrounded"
)

// Grounding reasons.
const (
	GroundReasonQuote         = "quote"
	GroundReasonObject        = "object"
	GroundReasonRegex         = "regex"
	GroundReasonNoEvidence    = "no_evidence"
	GroundReasonQuoteNotFound = "quote_not_found"
)

// minQuoteTokens is the shortest quote that counts as evidence: one word such as
// "yes" occurs in almost any window.
const minQuoteTokens = 2

// minObjectRunes is the shortest object value that counts as evidence.
const minObjectRunes = 3

// groundCandidates checks each model proposal against the full text of the
// window's turns (the prompt may have truncated them). A quote found outside
// the cited turns re-points the provenance at the turns that contain it.
func groundCandidates(cands []Candidate, w Window) {
	text := make(map[string]string, len(w.Turns))
	order := make([]string, 0, len(w.Turns))
	for _, t := range w.Turns {
		text[t.EventID] = foldForMatch(t.Content)
		order = append(order, t.EventID)
	}
	for i := range cands {
		groundOne(&cands[i], text, order)
	}
}

func groundOne(c *Candidate, text map[string]string, order []string) {
	quote := foldForMatch(c.Evidence)
	if quote != "" && len(strings.Fields(quote)) >= minQuoteTokens {
		if containsIn(text, c.SourceEventIDs, quote) {
			c.Grounding, c.GroundingReason = GroundingGrounded, GroundReasonQuote
			return
		}
		if hits := matching(text, order, quote); len(hits) > 0 {
			c.SourceEventIDs = hits
			c.Grounding, c.GroundingReason = GroundingGrounded, GroundReasonQuote
			return
		}
		c.Grounding, c.GroundingReason = GroundingUngrounded, GroundReasonQuoteNotFound
		return
	}
	object := foldForMatch(c.Object)
	if utf8.RuneCountInString(object) >= minObjectRunes && containsIn(text, c.SourceEventIDs, object) {
		c.Grounding, c.GroundingReason = GroundingGrounded, GroundReasonObject
		return
	}
	c.Grounding, c.GroundingReason = GroundingUngrounded, GroundReasonNoEvidence
}

func containsIn(text map[string]string, ids []string, needle string) bool {
	for _, id := range ids {
		if hasPhrase(text[id], needle) {
			return true
		}
	}
	return false
}

func matching(text map[string]string, order []string, needle string) []string {
	var out []string
	for _, id := range order {
		if hasPhrase(text[id], needle) {
			out = append(out, id)
		}
	}
	return out
}

// hasPhrase reports whether needle occurs in hay on word boundaries; both are
// already folded, so words are separated by single spaces.
func hasPhrase(hay, needle string) bool {
	if needle == "" {
		return false
	}
	return strings.Contains(" "+hay+" ", " "+needle+" ")
}

// foldForMatch lowercases, turns every rune that is not a letter or a digit into
// a space and collapses spaces. Diacritics are kept: "hôm qua" and "hom qua" are
// different words in Vietnamese.
func foldForMatch(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	space := true
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.Is(unicode.Mn, r) {
			b.WriteRune(unicode.ToLower(r))
			space = false
			continue
		}
		if !space {
			b.WriteByte(' ')
			space = true
		}
	}
	return strings.TrimSpace(b.String())
}
