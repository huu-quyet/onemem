package memory

import (
	"context"
	"strings"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/usecase/assemble"
)

// DefaultRegistryEmbedDeadline bounds the query embedding of a registry lookup.
const DefaultRegistryEmbedDeadline = 300 * time.Millisecond

// maxSkillLineRunes caps the one-line summary injected for a skill. The body of
// a skill never enters the context window; only its name and this line do.
const maxSkillLineRunes = 160

// Registry selects the registry entries injected into the cold blocks.
type Registry struct {
	Store         RegistryStore
	Embedder      llm.Embedder
	EmbedDeadline time.Duration
}

// Selection is what one recall turn injects: at most two skill metadata lines
// and at most one procedure. Degraded names the stages that fell back.
type Selection struct {
	Skills         []assemble.Skill
	SkillScores    []float64
	Procedure      *assemble.Procedure
	ProcedureScore float64
	Degraded       []string
}

// Select ranks active skills and procedures for the query text. Embeddings are
// used when an embedder is configured; the store falls back to lexical ranking
// when the vector is empty.
func (r Registry) Select(ctx context.Context, scope domain.Scope, text string, pol policy.Policy) (Selection, error) {
	var sel Selection
	if strings.TrimSpace(text) == "" {
		return sel, nil
	}
	vec, code := r.queryVector(ctx, text)
	if code != "" {
		sel.Degraded = append(sel.Degraded, code)
	}

	limits := pol.SkillMetadataLimit()
	if limits > 0 {
		skills, scores, err := r.selectSkills(ctx, scope, text, vec, limits)
		if err != nil {
			return sel, err
		}
		sel.Skills = skills
		sel.SkillScores = scores
	}

	proc, score, err := r.selectProcedure(ctx, scope, text, vec)
	if err != nil {
		return sel, err
	}
	sel.Procedure = proc
	sel.ProcedureScore = score
	return sel, nil
}

// selectSkills returns at most limit metadata lines. Only name and a one-line
// description are kept: the body stays out of the context window.
func (r Registry) selectSkills(ctx context.Context, scope domain.Scope, text string, vec []float32, limit int) ([]assemble.Skill, []float64, error) {
	hits, err := r.Store.SearchSkills(ctx, scope, domain.RegistryQuery{
		Statuses: []string{domain.RegistryActive},
		AgentID:  scope.AgentID,
		Limit:    limit,
	}, text, vec)
	if err != nil {
		return nil, nil, err
	}
	out := make([]assemble.Skill, 0, limit)
	scores := make([]float64, 0, limit)
	for _, hit := range hits {
		if len(out) >= limit {
			break
		}
		out = append(out, assemble.Skill{
			ID:          hit.Skill.ID,
			Name:        hit.Skill.Name,
			Description: oneLine(hit.Skill.Description, maxSkillLineRunes),
		})
		scores = append(scores, hit.Score)
	}
	return out, scores, nil
}

// queryVector embeds the query text, reporting a degraded code instead of an
// error so a missing or failing embedder still yields lexical results.
func (r Registry) queryVector(ctx context.Context, text string) ([]float32, string) {
	if r.Embedder == nil {
		return nil, llm.CodeNoEmbedding
	}
	deadline := r.EmbedDeadline
	if deadline <= 0 {
		deadline = DefaultRegistryEmbedDeadline
	}
	ectx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	vecs, err := r.Embedder.Embed(ectx, llm.KindQuery, []string{text})
	if err != nil {
		switch {
		case llm.IsCode(err, llm.CodeTimeout):
			return nil, llm.CodeTimeout
		case llm.IsCode(err, llm.CodeDimMismatch):
			return nil, llm.CodeDimMismatch
		default:
			return nil, llm.CodeUnavailable
		}
	}
	if len(vecs) == 0 || len(vecs[0]) == 0 {
		return nil, llm.CodeNoEmbedding
	}
	return vecs[0], ""
}

// oneLine collapses whitespace and clips to limit runes. It keeps the injected
// summary to a single line whatever the skill description contains.
func oneLine(s string, limit int) string {
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	if limit <= 1 {
		return string(runes[:limit])
	}
	return strings.TrimSpace(string(runes[:limit-1])) + "…"
}
