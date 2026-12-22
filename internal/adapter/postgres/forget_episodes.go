package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
)

// forgetEpisodes deletes the episodes a forget selector reaches. An episode
// quotes the goal and actions of the turns it was built from, so it cannot
// outlive them:
//   - session: every episode of the session;
//   - event ids and query: every episode citing a selected or tombstoned event;
//   - before: every episode that started before the cutoff;
//   - fact ids: none, because the selector leaves the journal intact.
func forgetEpisodes(ctx context.Context, tx pgx.Tx, scope domain.Scope, sel domain.ForgetSelector, tombstoned []string) (int, error) {
	var (
		pred string
		arg  any
	)
	switch {
	case sel.SessionID != "":
		if !domain.IsUUID(sel.SessionID) {
			return 0, nil
		}
		pred, arg = `session_id = $3::uuid`, sel.SessionID
	case sel.Before != nil:
		pred, arg = `started_at < $3`, sel.Before.UTC()
	case len(sel.FactIDs) > 0:
		return 0, nil
	default:
		ids := make([]string, 0, len(sel.EventIDs)+len(tombstoned))
		for _, id := range append(append([]string(nil), sel.EventIDs...), tombstoned...) {
			if domain.IsUUID(id) {
				ids = append(ids, id)
			}
		}
		if len(ids) == 0 {
			return 0, nil
		}
		pred, arg = `event_ids && $3::text[]::uuid[]`, ids
	}
	tag, err := tx.Exec(ctx, `
		DELETE FROM onemem.episodes
		 WHERE tenant_id = $1 AND user_id = $2 AND `+pred,
		scope.TenantID, scope.UserID, arg)
	if err != nil {
		return 0, fmt.Errorf("delete episodes: %w", err)
	}
	return int(tag.RowsAffected()), nil
}
