package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/domain"
)

// DueForPurge lists tenants that still hold short-retention rows older than
// the cutoff. The definer function runs before any tenant context exists, so it
// is the only place that can see across tenants.
func (s *Store) DueForPurge(ctx context.Context, olderThan time.Duration, limit int) ([]string, error) {
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `
		SELECT tenant_id::text FROM onemem.tenants_due_for_purge($1::interval, $2)`,
		intervalArg(olderThan), limit)
	if err != nil {
		return nil, fmt.Errorf("due for purge: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// PurgeShortRetention redacts one batch of short-retention content for a
// tenant. Rows marked legal_hold are never selected, and closed facts keep
// their validity history so provenance stays honest.
func (s *Store) PurgeShortRetention(ctx context.Context, tenantID string, batch int, olderThan time.Duration) (domain.PurgeResult, error) {
	if _, err := uuid.Parse(tenantID); err != nil {
		return domain.PurgeResult{}, fmt.Errorf("purge: invalid tenant id")
	}
	if batch <= 0 || batch > 5000 {
		batch = 1000
	}
	res := domain.PurgeResult{TenantID: tenantID}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return res, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('onemem.tenant_id', $1, true)`, tenantID); err != nil {
		return res, err
	}

	// The cutoff comes from the database clock, the same clock that stamped
	// created_at and received_at and that tenants_due_for_purge compares with;
	// a host clock that runs behind would otherwise leave fresh rows unselected.
	var cutoff time.Time
	if err := tx.QueryRow(ctx, `SELECT now() - $1::interval`, intervalArg(olderThan)).Scan(&cutoff); err != nil {
		return res, fmt.Errorf("purge cutoff: %w", err)
	}
	rows, err := tx.Query(ctx, `
		SELECT facts, events FROM onemem.purge_short_retention($1::uuid, $2, $3)`,
		tenantID, cutoff, batch)
	if err != nil {
		return res, fmt.Errorf("purge retention: %w", err)
	}
	if rows.Next() {
		var facts, events int64
		if err := rows.Scan(&facts, &events); err != nil {
			rows.Close()
			return res, err
		}
		res.Facts = int(facts)
		res.Events = int(events)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, err
	}
	if res.Facts > 0 {
		if err := pruneRedactedEntities(ctx, tx, tenantID); err != nil {
			return res, fmt.Errorf("purge entities: %w", err)
		}
	}

	// An episode quotes the turns it was built from, so it goes with the first
	// short-retention event it cites that passed the cutoff, whether that event
	// was redacted in this batch or an earlier one. The tenant setting above
	// keeps the DELETE under row level security.
	tag, err := tx.Exec(ctx, `
		DELETE FROM onemem.episodes
		 WHERE id IN (
		   SELECT ep.id FROM onemem.episodes ep
		    WHERE ep.tenant_id = $1::uuid
		      AND EXISTS (
		            SELECT 1 FROM onemem.events e
		             WHERE e.tenant_id = ep.tenant_id
		               AND e.id = ANY (ep.event_ids)
		               AND coalesce(e.privacy->>'retention_class', '') = 'short'
		               AND e.received_at < $2)
		    ORDER BY ep.started_at
		    LIMIT $3)`, tenantID, cutoff, batch)
	if err != nil {
		return res, fmt.Errorf("purge episodes: %w", err)
	}
	res.Episodes = int(tag.RowsAffected())

	if res.Facts > 0 || res.Events > 0 || res.Episodes > 0 {
		if err := appendAuditTx(ctx, tx, tenantID, "system", "retention",
			"memory.purge", "tenant", tenantID,
			map[string]any{"facts": res.Facts, "events": res.Events, "episodes": res.Episodes}); err != nil {
			return res, err
		}
	}
	return res, tx.Commit(ctx)
}

// intervalArg renders a duration as a PostgreSQL interval literal. Passing a
// string keeps the value independent of pgx interval encoding choices.
func intervalArg(d time.Duration) string {
	return fmt.Sprintf("%d seconds", int64(d.Seconds()))
}
