package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/fts"
)

// registerEvents returns the journal events behind the decisions, lessons and
// habits a selector names by id or by text. A habit matches only by its full name,
// alias or id, so a common word does not redact every turn that used a tool. A register row restates its event, so the
// caller redacts these with the rest of the selection.
func registerEvents(ctx context.Context, tx pgx.Tx, scope domain.Scope, sel domain.ForgetSelector) ([]string, error) {
	var (
		query string
		args  = []any{scope.TenantID, scope.UserID}
	)
	switch {
	case len(sel.FactIDs) > 0:
		// Recall hands out decision and lesson ids next to fact ids, so all are
		// accepted.
		query = `SELECT event_id::text FROM onemem.decisions
		          WHERE tenant_id = $1 AND user_id = $2 AND id = ANY($3::text[]::uuid[])
		         UNION
		         SELECT event_id::text FROM onemem.lessons
		          WHERE tenant_id = $1 AND user_id = $2 AND id = ANY($3::text[]::uuid[])`
		args = append(args, validUUIDs(sel.FactIDs))
	case sel.Query != "":
		terms := fts.Terms(sel.Query)
		if len(terms) == 0 {
			return nil, nil
		}
		query = `
			SELECT event_id::text FROM onemem.decisions
			 WHERE tenant_id = $1 AND user_id = $2
			   AND (search_tsv @@ to_tsquery('simple', $3)
			        OR position(lower($4) in lower(statement || ' ' || rationale)) > 0)
			UNION
			SELECT event_id::text FROM onemem.lessons
			 WHERE tenant_id = $1 AND user_id = $2
			   AND (search_tsv @@ to_tsquery('simple', $3)
			        OR position(lower($4) in lower(statement || ' ' || mistake || ' ' || guard)) > 0)
			UNION
			SELECT event_id::text FROM onemem.habit_observations
			 WHERE tenant_id = $1 AND user_id = $2
			   AND lower(btrim($4)) IN (lower(name), lower(alias), lower(entity_id))
			LIMIT $5`
		args = append(args, fts.PGQuery(terms, false), sel.Query, forgetQueryLimit)
	default:
		return nil, nil
	}
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("resolve register rows to forget: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
