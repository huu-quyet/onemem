package retrieve

import (
	"strings"
	"unicode"
)

// maxExcerptAnchors bounds how many term occurrences are tried as window
// anchors, so a pathological document cannot make excerpting quadratic.
const maxExcerptAnchors = 64

// excerptToken is one word of the document: its rune span and whether it is a
// query term (the index into the term list, or -1).
type excerptToken struct {
	start, end int
	term       int
}

// rerankExcerpt returns at most maxRunes runes of text for the cross-encoder.
// A cross-encoder's cost grows with the tokens of every (query, document) pair,
// so a long conversational turn is cut to the passage that matched: the window
// covering the most distinct query terms (then the most occurrences, then the
// earliest), aligned to word boundaries. A text within the bound, or a bound of
// zero or less, is returned unchanged; with no term in the text the excerpt is
// the leading words. Only the reranker sees the excerpt: the recalled item keeps
// its full content.
func rerankExcerpt(text string, terms []string, maxRunes int) string {
	runes := []rune(text)
	if maxRunes <= 0 || len(runes) <= maxRunes {
		return text
	}
	toks := excerptTokens(runes, terms)
	if len(toks) == 0 {
		return strings.TrimSpace(string(runes[:maxRunes]))
	}

	// Anchor candidates: the document start, and a quarter-window before each
	// term occurrence so the match sits inside the passage rather than on its
	// first character.
	starts := []int{0}
	lead := maxRunes / 4
	for _, t := range toks {
		if t.term < 0 {
			continue
		}
		if len(starts) > maxExcerptAnchors {
			break
		}
		starts = append(starts, wordStartAtOrAfter(toks, t.start-lead))
	}

	best, bestDistinct, bestHits := 0, -1, -1
	for _, s := range starts {
		distinct, hits := windowScore(toks, s, s+maxRunes, len(terms))
		if distinct > bestDistinct || (distinct == bestDistinct && hits > bestHits) {
			best, bestDistinct, bestHits = s, distinct, hits
		}
	}
	return excerptAt(runes, toks, best, maxRunes)
}

// excerptTokens splits runes into words (letters, digits, marks) and marks the
// ones equal to a query term after lower-casing. fts.Terms already lower-cases
// and de-duplicates the query, so the comparison is exact.
func excerptTokens(runes []rune, terms []string) []excerptToken {
	index := make(map[string]int, len(terms))
	for i, t := range terms {
		index[t] = i
	}
	var toks []excerptToken
	start := -1
	flush := func(end int) {
		if start < 0 {
			return
		}
		term := -1
		if i, ok := index[strings.ToLower(string(runes[start:end]))]; ok {
			term = i
		}
		toks = append(toks, excerptToken{start: start, end: end, term: term})
		start = -1
	}
	for i, r := range runes {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) {
			if start < 0 {
				start = i
			}
			continue
		}
		flush(i)
	}
	flush(len(runes))
	return toks
}

// wordStartAtOrAfter returns the start of the first word beginning at or after
// pos (pos below zero means the document start).
func wordStartAtOrAfter(toks []excerptToken, pos int) int {
	if pos <= 0 {
		return 0
	}
	for _, t := range toks {
		if t.start >= pos {
			return t.start
		}
	}
	return toks[len(toks)-1].start
}

// windowScore counts the distinct query terms and the term occurrences whose
// words lie entirely inside [from, to).
func windowScore(toks []excerptToken, from, to, nTerms int) (distinct, hits int) {
	seen := make([]bool, nTerms)
	for _, t := range toks {
		if t.term < 0 || t.start < from {
			continue
		}
		if t.end > to {
			break
		}
		hits++
		if !seen[t.term] {
			seen[t.term] = true
			distinct++
		}
	}
	return distinct, hits
}

// excerptAt cuts maxRunes runes from start, ending after the last whole word
// that fits; a single word longer than the bound is cut mid-word.
func excerptAt(runes []rune, toks []excerptToken, start, maxRunes int) string {
	limit := start + maxRunes
	if limit > len(runes) {
		limit = len(runes)
	}
	end := limit
	if limit < len(runes) {
		end = start
		for _, t := range toks {
			if t.start < start {
				continue
			}
			if t.end > limit {
				break
			}
			end = t.end
		}
		if end == start {
			end = limit
		}
	}
	return strings.TrimSpace(string(runes[start:end]))
}
