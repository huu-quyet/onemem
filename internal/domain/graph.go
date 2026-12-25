package domain

import (
	"strings"
	"time"
	"unicode"
)

// Bounds of one walk through the facts. They limit what is followed and returned. A name
// that very many facts share still costs the reading of those facts.
const (
	// MaxWalkAbout is the length of the question in characters. Each of its words is
	// looked for in every name.
	MaxWalkAbout     = 500
	MaxWalkDepth     = 3
	MaxWalkLimit     = 50
	WalkFactsPerStep = 50
	WalkStartNames   = 10
)

// WalkQuery asks for the facts connected to the names in About.
type WalkQuery struct {
	About string
	// Depth is the number of facts between a name in About and the farthest result.
	Depth         int
	Limit         int
	MinConfidence float64
	ValidAt       *time.Time
}

// LinkedFact is one step of a walk.
type LinkedFact struct {
	FactHit
	Subject   string
	Predicate string
	Object    string
	// Step is 1 for a fact that names something in the question.
	Step int
	// Via is the name through which the walk reached the fact.
	Via string
	// Replaces is the statement that was true before this one.
	Replaces string
}

// NameWords splits text into the lowercase words that entity names are compared by.
func NameWords(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r)
	})
}
