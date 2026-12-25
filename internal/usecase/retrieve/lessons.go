package retrieve

import (
	"context"
	"strings"

	"github.com/huu-quyet/onemem/internal/domain"
)

// KindLesson is the kind of a recalled lesson.
const KindLesson = "lesson"

// lessonCandidates is the lesson source: what went wrong before and how to avoid
// it. It is lexical; a note that carried a lesson is also a fact, and the fact is
// what a question in other words finds.
func (r *Retriever) lessonCandidates(ctx context.Context, scope domain.Scope, q domain.Query, want int) ([]Candidate, error) {
	hits, err := r.Store.RecallLessons(ctx, scope, q)
	if err != nil {
		return nil, err
	}
	if widen(q, want, len(hits)) {
		loose := q
		loose.Any = true
		more, err := r.Store.RecallLessons(ctx, scope, loose)
		if err != nil {
			return nil, err
		}
		hits = mergeHits(hits, more, q.Limit, func(h domain.LessonHit) string { return h.ID })
	}
	out := make([]Candidate, 0, len(hits))
	for i, h := range hits {
		out = append(out, Candidate{
			ID:         h.ID,
			Kind:       KindLesson,
			Source:     "lesson_fts",
			Rank:       i + 1,
			Score:      h.Score,
			Content:    lessonText(h.Lesson),
			Confidence: h.Confidence,
			ValidFrom:  h.CreatedAt,
			Provenance: h.SourceEventIDs,
		})
	}
	return out, nil
}

func lessonText(l domain.Lesson) string {
	var b strings.Builder
	b.WriteString(l.Statement)
	if l.Mistake != "" && l.Mistake != l.Statement {
		b.WriteString("\nMistake: " + l.Mistake)
	}
	if l.Guard != "" && l.Guard != l.Statement {
		b.WriteString("\nGuard: " + l.Guard)
	}
	return b.String()
}

// preferLessons drops the fact and the journal hit that restate a recalled
// lesson: they come from the same event and say less. The lesson takes the place
// of the best of them. A decision keeps its own item, because the lesson attached
// to it does not repeat it. cands is ordered best first.
func preferLessons(cands []Candidate) []Candidate {
	lessonOf := map[string]Candidate{}
	for _, c := range cands {
		if c.Kind == KindLesson && len(c.Provenance) == 1 {
			lessonOf[c.Provenance[0]] = c
		}
	}
	if len(lessonOf) == 0 {
		return cands
	}
	out := make([]Candidate, 0, len(cands))
	placed := map[string]bool{}
	for _, c := range cands {
		if c.Kind != KindDecision && len(c.Provenance) == 1 {
			if lesson, ok := lessonOf[c.Provenance[0]]; ok {
				if placed[lesson.ID] {
					continue
				}
				placed[lesson.ID] = true
				lesson.Fused = c.Fused
				c = lesson
			}
		}
		out = append(out, c)
	}
	return out
}
