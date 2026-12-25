package postgres

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
)

// maxNameMatches bounds the names compared word by word with the question.
const maxNameMatches = 500

// startNames finds the entities a question names. A name counts when the question has
// all of its words; only without such a name is a shared word enough, because a word
// like "project" is part of many names.
func startNames(ctx context.Context, tx pgx.Tx, scope domain.Scope, about string) ([]string, error) {
	asked := map[string]bool{}
	var like []string
	for _, word := range domain.NameWords(about) {
		if !asked[word] {
			asked[word] = true
			like = append(like, "%"+word+"%")
		}
	}
	if len(like) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `
SELECT id::text, name FROM onemem.entities
 WHERE tenant_id = $1 AND user_id = $2 AND name ILIKE ANY($3::text[])
 ORDER BY length(name), name, id
 LIMIT $4`, scope.TenantID, scope.UserID, like, maxNameMatches)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type match struct {
		id   string
		hits int
	}
	var whole, part []match
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		words := domain.NameWords(name)
		hits := 0
		for _, word := range words {
			if asked[word] {
				hits++
			}
		}
		switch {
		case hits == 0: // the letters of the question inside another word
		case hits == len(words):
			whole = append(whole, match{id, hits})
		default:
			part = append(part, match{id, hits})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(whole) == 0 {
		whole = part
	}
	slices.SortStableFunc(whole, func(a, b match) int { return b.hits - a.hits })
	ids := make([]string, 0, domain.WalkStartNames)
	for _, m := range whole[:min(len(whole), domain.WalkStartNames)] {
		ids = append(ids, m.id)
	}
	return ids, nil
}

// walkStep reads the facts linked to the names of the frontier, and the other names
// they lead to. What the caller may not see is left out here, not from the result: a
// fact that is hidden must not be a bridge between two that are not.
const walkStep = `
WITH linked AS (
  SELECT DISTINCT ON (f.id) f.id, e.name AS via
    FROM unnest($3::text[]::uuid[]) WITH ORDINALITY AS front(entity_id, place)
    JOIN onemem.fact_entities fe ON fe.tenant_id = $1 AND fe.entity_id = front.entity_id
    JOIN onemem.entities e ON e.id = fe.entity_id
    JOIN onemem.memory_facts f ON f.id = fe.fact_id
   WHERE f.tenant_id = $1 AND f.user_id = $2 AND NOT (f.id = ANY($4::text[]::uuid[]))
     AND f.tx_to IS NULL
     AND (($5::timestamptz IS NULL AND f.valid_to IS NULL)
       OR ($5::timestamptz IS NOT NULL AND f.valid_from <= $5 AND (f.valid_to IS NULL OR f.valid_to > $5)))
     AND f.confidence >= $6
     AND (f.scope <> 'project' OR f.scope_key = $7)
   ORDER BY f.id, front.place
)
SELECT f.id::text, f.kind, f.statement, f.confidence, f.valid_from, f.valid_to, f.source_event_ids::text[],
       ` + factTags + `,
       coalesce(f.subject, ''), coalesce(f.predicate, ''), coalesce(f.object, ''), linked.via,
       coalesce((SELECT old.statement FROM onemem.memory_facts old
                  WHERE old.id = f.supersedes_id AND old.tenant_id = $1 AND old.user_id = $2
                    AND old.statement <> '[REDACTED]' AND (old.scope <> 'project' OR old.scope_key = $7)), ''),
       ARRAY(SELECT fe.entity_id::text FROM onemem.fact_entities fe
              WHERE fe.tenant_id = $1 AND fe.fact_id = f.id ORDER BY fe.role, fe.entity_id)
  FROM linked JOIN onemem.memory_facts f ON f.id = linked.id
 ORDER BY f.confidence DESC, f.valid_from DESC, f.id
 LIMIT $8`

// WalkFacts follows the names that facts share, starting from the names in q.About,
// and returns the nearest facts first.
func (s *Store) WalkFacts(ctx context.Context, scope domain.Scope, q domain.WalkQuery) ([]domain.LinkedFact, error) {
	depth := min(max(q.Depth, 1), domain.MaxWalkDepth)
	limit := min(max(q.Limit, 1), 100)
	var out []domain.LinkedFact
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		frontier, err := startNames(ctx, tx, scope, q.About)
		if err != nil {
			return err
		}
		known := map[string]bool{}
		for _, id := range frontier {
			known[id] = true
		}
		found := []string{}
		for step := 1; step <= depth && len(frontier) > 0 && len(out) < limit; step++ {
			rows, err := tx.Query(ctx, walkStep, scope.TenantID, scope.UserID, frontier, found, q.ValidAt,
				q.MinConfidence, scope.ScopeKey, domain.WalkFactsPerStep)
			if err != nil {
				return err
			}
			frontier = nil
			for rows.Next() {
				f := domain.LinkedFact{Step: step}
				var names []string
				if err := rows.Scan(&f.ID, &f.Kind, &f.Statement, &f.Confidence, &f.ValidFrom, &f.ValidTo,
					&f.SourceEventIDs, &f.Tags, &f.Subject, &f.Predicate, &f.Object, &f.Via, &f.Replaces, &names); err != nil {
					rows.Close()
					return err
				}
				out = append(out, f)
				found = append(found, f.ID)
				for _, id := range names {
					if !known[id] {
						known[id] = true
						frontier = append(frontier, id)
					}
				}
			}
			if err := rows.Err(); err != nil {
				return err
			}
		}
		return nil
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, err
}
