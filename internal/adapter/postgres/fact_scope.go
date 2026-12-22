package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
)

// sourceScopeKey resolves the project key of a fact derived from several
// journal events: the single well-formed x-exp.scope_key its sources carry, or
// "" when they carry none or name several projects (domain.ResolveScopeKey).
func sourceScopeKey(ctx context.Context, tx pgx.Tx, scope domain.Scope, sources []string) (string, error) {
	ids := make([]string, 0, len(sources))
	for _, id := range sources {
		if domain.IsUUID(id) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return "", nil
	}
	rows, err := tx.Query(ctx, `
		SELECT DISTINCT coalesce(extra->>'x-exp.scope_key', '')
		  FROM onemem.events
		 WHERE tenant_id = $1 AND user_id = $2 AND id = ANY($3::text[]::uuid[])`,
		scope.TenantID, scope.UserID, ids)
	if err != nil {
		return "", fmt.Errorf("resolve source scope: %w", err)
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return "", err
		}
		keys = append(keys, k)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	return domain.ResolveScopeKey(keys), nil
}
