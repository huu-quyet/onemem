package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/fts"
)

// RecallLessons ranks the user's lessons by full text over the statement, the
// mistake and the guard. A lesson of another project is left out.
func (s *Store) RecallLessons(ctx context.Context, scope domain.Scope, q domain.Query) ([]domain.LessonHit, error) {
	terms := fts.Terms(q.Text)
	if len(terms) == 0 {
		return nil, nil
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 8
	}
	var out []domain.LessonHit
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id::text, statement, mistake, guard, coalesce(decision_id::text, ''), event_id::text,
			       confidence, source_event_ids::text[], created_at,
			       ts_rank(search_tsv, to_tsquery('simple', $4))::float8 AS score
			  FROM onemem.lessons
			 WHERE tenant_id = $1 AND user_id = $2
			   AND (scope <> 'project' OR scope_key = $3)
			   AND search_tsv @@ to_tsquery('simple', $4)
			   AND confidence >= $5
			   AND ($6::timestamptz IS NULL OR created_at <= $6)
			 ORDER BY score DESC, created_at DESC, statement, id
			 LIMIT $7`, scope.TenantID, scope.UserID, scope.ScopeKey, fts.PGQuery(terms, q.Any),
			q.MinConfidence, q.ValidAt, min(limit, 100))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var h domain.LessonHit
			if err := rows.Scan(&h.ID, &h.Statement, &h.Mistake, &h.Guard, &h.DecisionID, &h.EventID,
				&h.Confidence, &h.SourceEventIDs, &h.CreatedAt, &h.Score); err != nil {
				return err
			}
			out = append(out, h)
		}
		return rows.Err()
	})
	return out, err
}
