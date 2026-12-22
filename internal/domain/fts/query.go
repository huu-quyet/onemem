// Package fts builds the lexical query shared by both storage backends.
//
// The same token list drives PostgreSQL to_tsquery and the in-process term scorer so the two
// stores match the same documents. Tokens contain only letters, digits and
// combining marks, which keeps the generated query free of operator syntax.
package fts

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxTerms bounds the query so a long prompt cannot turn into a huge tsquery.
const MaxTerms = 12

// minTokenRunes drops one-character noise; two is the shortest useful term in
// Vietnamese and English.
const minTokenRunes = 2

// stopwords are function words that carry no retrieval signal. Negations such
// as "not"/"không" stay because they flip meaning.
var stopwords = map[string]bool{
	// Vietnamese
	"la": true, "là": true, "lam": true, "làm": true, "sao": true, "gi": true, "gì": true,
	"cua": true, "của": true, "va": true, "và": true, "co": true, "có": true,
	"cho": true, "thi": true, "thì": true, "nhu": true, "như": true, "thế": true,
	"nao": true, "nào": true, "toi": true, "tôi": true, "ban": true, "bạn": true,
	"hay": true, "hãy": true, "duoc": true, "được": true, "mot": true, "một": true,
	"nhung": true, "những": true, "cac": true, "các": true, "nay": true, "này": true,
	"đó": true, "khi": true, "để": true, "de": true, "voi": true, "với": true,
	"ra": true, "vao": true, "vào": true, "lên": true, "neu": true, "nếu": true, "ma": true, "mà": true,
	// English
	"the": true, "a": true, "an": true, "to": true, "for": true, "in": true, "on": true,
	"is": true, "are": true, "was": true, "were": true, "be": true, "do": true, "does": true,
	"did": true, "with": true, "and": true, "or": true, "can": true, "could": true,
	"how": true, "what": true, "which": true, "who": true, "when": true, "where": true,
	"i": true, "you": true, "it": true, "this": true, "that": true, "of": true,
}

// Terms normalizes free text into a bounded, deduplicated token list. Unicode
// is lowercased but not stripped of diacritics: each backend applies its own
// tokenizer (PostgreSQL "simple" keeps them),
// and both sides see the same input text.
func Terms(text string) []string {
	out := make([]string, 0, 8)
	seen := make(map[string]bool, 8)

	var b strings.Builder
	flush := func() {
		if b.Len() == 0 {
			return
		}
		tok := b.String()
		b.Reset()
		if utf8.RuneCountInString(tok) < minTokenRunes || stopwords[tok] || seen[tok] {
			return
		}
		seen[tok] = true
		out = append(out, tok)
	}
	for _, r := range strings.ToLower(text) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) {
			b.WriteRune(r)
			continue
		}
		flush()
	}
	flush()

	if len(out) > MaxTerms {
		out = out[:MaxTerms]
	}
	return out
}

// PGQuery renders terms for PostgreSQL to_tsquery: AND when any is false, OR
// when it is true. Tokens are alphanumeric, so no quoting is needed.
func PGQuery(terms []string, any bool) string {
	op := " & "
	if any {
		op = " | "
	}
	return strings.Join(terms, op)
}
