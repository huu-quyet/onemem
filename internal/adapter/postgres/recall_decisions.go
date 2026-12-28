package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/fts"
)

const decisionHitColumns = `
	SELECT id::text, statement, status, topic, rationale, scope, scope_key,
	       coalesce(session_id::text, ''), event_id::text, source_event_ids::text[],
	       valid_from, valid_to, created_at`

// decisionsInForce filters by owner, project and time. Rejected and superseded
// decisions are never current; with a valid_at ($4), a superseded one counts for
// the time it held.
const decisionsInForce = `
	FROM onemem.decisions
	WHERE tenant_id = $1 AND user_id = $2
	  AND (scope <> 'project' OR scope_key = $3)
	  AND (($4::timestamptz IS NULL AND (status = 'accepted' OR ($5 AND status = 'proposed')))
	    OR ($4::timestamptz IS NOT NULL AND valid_from <= $4 AND (valid_to IS NULL OR valid_to > $4)))`

// RecallDecisions ranks the decisions in force by full text over statement,
// topic and rationale.
func (s *Store) RecallDecisions(ctx context.Context, scope domain.Scope, q domain.Query) ([]domain.DecisionHit, error) {
	terms := fts.Terms(q.Text)
	if len(terms) == 0 {
		return nil, nil
	}
	return s.decisionHits(ctx, scope, q, decisionHitColumns+`,
	       ts_rank(search_tsv, to_tsquery('simple', $6))::float8 AS score`+decisionsInForce+`
	  AND search_tsv @@ to_tsquery('simple', $6)
	ORDER BY score DESC, created_at DESC, statement, id
	LIMIT $7`, fts.PGQuery(terms, q.Any))
}

// RecallDecisionsVector ranks the decisions in force by cosine similarity.
func (s *Store) RecallDecisionsVector(ctx context.Context, scope domain.Scope, q domain.Query, vec []float32) ([]domain.DecisionHit, error) {
	if len(vec) == 0 {
		return nil, nil
	}
	return s.decisionHits(ctx, scope, q, decisionHitColumns+`,
	       1 - (embedding <=> $6::vector) AS score`+decisionsInForce+`
	  AND embedding IS NOT NULL
	ORDER BY score DESC, created_at DESC, statement, id
	LIMIT $7`, vectorLiteral(vec))
}

func (s *Store) decisionHits(ctx context.Context, scope domain.Scope, q domain.Query, query string, match any) ([]domain.DecisionHit, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = 8
	}
	var out []domain.DecisionHit
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, query, scope.TenantID, scope.UserID, scope.ScopeKey,
			q.ValidAt, q.Proposed, match, min(limit, 100))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var h domain.DecisionHit
			if err := rows.Scan(&h.ID, &h.Statement, &h.Status, &h.Topic, &h.Rationale, &h.Scope, &h.ScopeKey,
				&h.SessionID, &h.EventID, &h.SourceEventIDs, &h.ValidFrom, &h.ValidTo, &h.CreatedAt, &h.Score); err != nil {
				return err
			}
			out = append(out, h)
		}
		return rows.Err()
	})
	return out, err
}

// DecisionByID reads what the embedding worker needs of one of the user's
// decisions: its text and status.
func (s *Store) DecisionByID(ctx context.Context, scope domain.Scope, id string) (domain.Decision, error) {
	var d domain.Decision
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT id::text, statement, status, topic, rationale FROM onemem.decisions
			 WHERE tenant_id = $1 AND user_id = $2 AND id::text = $3`, scope.TenantID, scope.UserID, id).
			Scan(&d.ID, &d.Statement, &d.Status, &d.Topic, &d.Rationale)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return d, domain.ErrNotFound
	}
	return d, err
}

// SetDecisionEmbedding stores the vector of a live decision that has none yet.
func (s *Store) SetDecisionEmbedding(ctx context.Context, scope domain.Scope, id, model string, vec []float32) error {
	if err := domain.CheckRegistryEmbedding(scope, id, vec); err != nil {
		return err
	}
	return s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE onemem.decisions SET embedding = $4::vector, embedding_model = $5
			 WHERE tenant_id = $1 AND user_id = $2 AND id::text = $3
			   AND embedding IS NULL AND status IN ('accepted', 'proposed')`,
			scope.TenantID, scope.UserID, id, vectorLiteral(vec), model)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return domain.ErrNotFound
		}
		return nil
	})
}
