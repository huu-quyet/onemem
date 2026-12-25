package extract

import (
	"crypto/sha256"
	"encoding/hex"
	"math"
	"regexp"
	"strings"
	"unicode"

	"github.com/huu-quyet/onemem/internal/domain/policy"
)

// Candidate kinds. They match the vocabulary of memory_candidates.proposed_kind
// and are narrower than memory_facts.kind on purpose: a proposal is reviewed
// before it can widen.
const (
	KindFact     = "fact"
	KindProfile  = "profile"
	KindDecision = "decision"
)

// Tier names for the stats a job reports.
const (
	TierRegex = "t1"
	TierDup   = "t2"
	TierNew   = "t3"
	TierModel = "t4"
)

// Defaults for the quality gates. The dedupe threshold is the documented 0.92;
// novelty sits below it so a restatement that is not a verbatim duplicate is
// still dropped, and the confidence floor keeps a hedge out of the journal.
const (
	DefaultDedupeThreshold  = policy.DefaultDedupeThreshold
	DefaultNoveltyThreshold = policy.DefaultNoveltyThreshold
	DefaultMinConfidence    = 0.35
)

// Candidate is one proposal produced by a tier, before it is written.
type Candidate struct {
	Kind           string
	Statement      string
	Subject        string
	Predicate      string
	Object         string
	Confidence     float64
	SourceEventIDs []string
	DedupeKey      string
	Tier           string
	// Evidence is the model's verbatim quote from a source turn (extract-v3).
	Evidence string
	// Grounding and GroundingReason record the quote gate (grounding.go).
	Grounding       string
	GroundingReason string
	// Vector is filled by the extractor when an embedder is configured. It is
	// never persisted: the fact gets its own embedding at accept time.
	Vector []float32
}

// KnownFact is a live fact a window is compared against. Vector is empty when
// the caller has no embedder, in which case comparison falls back to text.
type KnownFact struct {
	ID        string
	Kind      string
	Statement string
	Subject   string
	Predicate string
	Object    string
	Vector    []float32
}

var (
	// Explicit memory markers. The captured group is the clause to remember,
	// which is what the journal records, not the sentence that asked for it.
	rememberPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)^\s*(?:please\s+)?remember(?:\s+that)?\s*[:,]?\s+(.+)$`),
		regexp.MustCompile(`(?i)^\s*(?:hãy\s+)?(?:ghi nhớ|nhớ)(?:\s+rằng)?\s*[:,]?\s+(.+)$`),
	}
	namePatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)^\s*my\s+name\s+is\s+([\p{L}][\p{L}\p{M}\s'.-]{0,60})$`),
		regexp.MustCompile(`(?i)^\s*(?:tôi|mình)\s+(?:tên\s+là|tên\s+tôi\s+là)\s+([\p{L}][\p{L}\p{M}\s'.-]{0,60})$`),
	}
	preferencePatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)^\s*(?:i\s+(?:prefer|like|love|always|never))\s+(.{2,200})$`),
		regexp.MustCompile(`(?i)^\s*(?:tôi|mình)\s+(?:thích|muốn|luôn|không\s+bao\s+giờ)\s+(.{2,200})$`),
	}
	decisionPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)^\s*(?:we|i)\s+(?:have\s+)?decided(?:\s+(?:to|that))?\s+(.{2,200})$`),
		regexp.MustCompile(`(?i)^\s*(?:chúng\s+tôi|tôi|mình)\s+quyết\s+định\s+(.{2,200})$`),
	}
	// Only an address the speaker claims: a pasted log or a colleague's address
	// must not become theirs.
	emailPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\bmy\s+(?:e-?mail|mail)(?:\s+address)?\s+is\s*:?\s*([\w.+-]+@[\w-]+(?:\.[\w-]+)+)`),
		regexp.MustCompile(`(?i)(?:^|\s)(?:e-?mail|mail)\s+(?:của\s+)?(?:tôi|mình)\s+là\s*:?\s*([\w.+-]+@[\w-]+(?:\.[\w-]+)+)`),
	}
)

// RegexCandidates is tier 1: explicit markers, decisions and contact details
// parsed without a model. It is deliberately conservative: only a sentence that
// says it is memory-worthy becomes one.
func RegexCandidates(w Window) []Candidate {
	var out []Candidate
	for _, turn := range w.Turns {
		text := strings.TrimSpace(turn.Content)
		if text == "" {
			continue
		}
		switch turn.Kind {
		case "note":
			out = append(out, newCandidate(KindFact, text, turn.EventID, 0.8, TierRegex))
			continue
		}
		if turn.Role != "user" {
			continue
		}
		if m := firstMatch(rememberPatterns, text); m != "" {
			out = append(out, newCandidate(KindFact, m, turn.EventID, 0.85, TierRegex))
		}
		if m := firstMatch(namePatterns, text); m != "" {
			c := newCandidate(KindProfile, "Name: "+m, turn.EventID, 0.9, TierRegex)
			c.Subject, c.Predicate, c.Object = "user", "name", m
			out = append(out, c)
		}
		if m := firstMatch(preferencePatterns, text); m != "" {
			c := newCandidate(KindProfile, text, turn.EventID, 0.7, TierRegex)
			c.Subject, c.Predicate, c.Object = "user", "preference", normalize(m)
			out = append(out, c)
		}
		if m := firstMatch(decisionPatterns, text); m != "" {
			out = append(out, newCandidate(KindDecision, m, turn.EventID, 0.8, TierRegex))
		}
		if addr := strings.ToLower(firstMatch(emailPatterns, text)); addr != "" {
			c := newCandidate(KindFact, "Email: "+addr, turn.EventID, 0.6, TierRegex)
			c.Subject, c.Predicate, c.Object = "user", "email", addr
			out = append(out, c)
		}
	}
	return out
}

func firstMatch(patterns []*regexp.Regexp, text string) string {
	for _, re := range patterns {
		if m := re.FindStringSubmatch(text); len(m) == 2 {
			if clause := strings.TrimSpace(m[1]); clause != "" {
				return clause
			}
		}
	}
	return ""
}

func newCandidate(kind, statement, eventID string, confidence float64, tier string) Candidate {
	statement = collapse(statement)
	return Candidate{
		Kind:           kind,
		Statement:      statement,
		Confidence:     confidence,
		SourceEventIDs: []string{eventID},
		DedupeKey:      DedupeKey(kind, statement),
		Tier:           tier,
	}
}

// DedupeKey is the stable identity of a proposal. It hashes the kind and the
// normalized statement so re-extracting the same window lands on the same key
// and the unique index absorbs it.
func DedupeKey(kind, statement string) string {
	sum := sha256.Sum256([]byte(kind + "\x00" + normalize(statement)))
	return hex.EncodeToString(sum[:16])
}

// Dedupe is tier 2: drop a candidate that restates something already known or
// already proposed. With vectors the test is cosine similarity above the
// threshold; without them only a normalized-text identity counts.
func Dedupe(cands []Candidate, known []KnownFact, threshold float64) ([]Candidate, int) {
	if threshold <= 0 {
		threshold = DefaultDedupeThreshold
	}
	kept := make([]Candidate, 0, len(cands))
	suppressed := 0
	seen := map[string]bool{}
	for _, c := range cands {
		if c.DedupeKey == "" {
			// A candidate built outside the tiers may arrive without a key;
			// derive it so two unrelated keyless candidates never collapse.
			c.DedupeKey = DedupeKey(c.Kind, c.Statement)
		}
		if seen[c.DedupeKey] {
			suppressed++
			continue
		}
		duplicate := false
		for _, k := range known {
			if k.Kind != "" && !comparableKind(k.Kind, c.Kind) {
				continue
			}
			if Similarity(c, KnownFact{Statement: k.Statement, Vector: k.Vector}) >= threshold {
				duplicate = true
				break
			}
		}
		// A batch can restate itself, so compare against what this tier already
		// kept as well as against what the store already knows.
		for _, k := range kept {
			if duplicate {
				break
			}
			if !comparableKind(k.Kind, c.Kind) {
				continue
			}
			if Similarity(c, KnownFact{Statement: k.Statement, Vector: k.Vector}) >= threshold {
				duplicate = true
			}
		}
		if duplicate {
			suppressed++
			continue
		}
		seen[c.DedupeKey] = true
		kept = append(kept, c)
	}
	return kept, suppressed
}

// Novelty is tier 3: the candidate must clear the confidence floor and must not
// be a near-restatement of a known fact. It runs after Dedupe, so the band
// between the novelty and dedupe thresholds is what this tier removes.
func Novelty(cands []Candidate, known []KnownFact, threshold, minConfidence float64) ([]Candidate, int) {
	if threshold <= 0 {
		threshold = DefaultNoveltyThreshold
	}
	if minConfidence <= 0 {
		minConfidence = DefaultMinConfidence
	}
	kept := make([]Candidate, 0, len(cands))
	dropped := 0
	for _, c := range cands {
		if c.Confidence < minConfidence {
			dropped++
			continue
		}
		redundant := false
		for _, k := range known {
			if k.Kind != "" && !comparableKind(k.Kind, c.Kind) {
				continue
			}
			if Similarity(c, k) >= threshold {
				redundant = true
				break
			}
		}
		if redundant {
			dropped++
			continue
		}
		kept = append(kept, c)
	}
	return kept, dropped
}

// ComparableKinds reports whether two kinds describe the same memory, so the
// tiers do not compare a decision against a profile line.
func comparableKind(known, candidate string) bool {
	return known == candidate || (known == KindFact && candidate == KindFact)
}

// Similarity is cosine similarity when both sides carry a vector, and exact
// normalized-text identity otherwise. A vector on one side only is treated as
// no vector: mixing the two measures would compare unrelated numbers.
func Similarity(c Candidate, k KnownFact) float64 {
	if len(c.Vector) > 0 && len(k.Vector) > 0 && len(c.Vector) == len(k.Vector) {
		return Cosine(c.Vector, k.Vector)
	}
	if normalize(c.Statement) == normalize(k.Statement) {
		return 1
	}
	return 0
}

// Cosine is the cosine similarity of two equal-length vectors.
func Cosine(a, b []float32) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		x, y := float64(a[i]), float64(b[i])
		dot += x * y
		na += x * x
		nb += y * y
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

// normalize lowercases, collapses whitespace and strips trailing punctuation so
// two spellings of the same sentence share a dedupe key.
func normalize(s string) string {
	s = strings.ToLower(collapse(s))
	s = strings.TrimRightFunc(s, func(r rune) bool {
		return unicode.IsPunct(r) || unicode.IsSpace(r)
	})
	return s
}

// collapse folds runs of whitespace, including newlines, into single spaces.
func collapse(s string) string {
	fields := strings.Fields(s)
	return strings.Join(fields, " ")
}
