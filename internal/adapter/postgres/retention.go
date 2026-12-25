package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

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

// PurgeShortRetention erases one batch of short-retention events and facts of a
// tenant, with everything derived from them. A row that also rests on a
// legal_hold source stays.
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
	target := erasure{tenantID: tenantID, keepHeld: true}
	const due = ` AND privacy->>'retention_class' = 'short' AND `
	if target.events, err = purgeIDs(ctx, tx, `SELECT id::text FROM onemem.events
		WHERE tenant_id = $1`+due+`received_at < $2 AND content IS DISTINCT FROM '[REDACTED]'
		ORDER BY received_at LIMIT $3`, tenantID, cutoff, batch); err != nil {
		return res, err
	}
	// A fact is short-lived in its own right when one of its sources was.
	if target.facts, err = purgeIDs(ctx, tx, `SELECT id::text FROM onemem.memory_facts
		WHERE tenant_id = $1`+due+`created_at < $2 AND statement <> '[REDACTED]'
		ORDER BY created_at LIMIT $3`, tenantID, cutoff, batch); err != nil {
		return res, err
	}
	if len(target.events)+len(target.facts) == 0 {
		return res, nil
	}
	done, err := erase(ctx, tx, target)
	if err != nil {
		return res, fmt.Errorf("purge retention: %w", err)
	}
	res.Events = len(done.events) - done.summaries
	res.Facts = len(done.factIDs)
	res.Episodes, res.Lessons, res.Decisions, res.Habits = done.episodes, done.lessons, done.decisions, done.habits
	if err := settleErasure(ctx, tx, target); err != nil {
		return res, err
	}
	if err := appendAuditTx(ctx, tx, tenantID, "system", "retention",
		"memory.purge", "tenant", tenantID,
		map[string]any{"facts": res.Facts, "events": res.Events, "episodes": res.Episodes,
			"decisions": res.Decisions, "lessons": res.Lessons, "habits": res.Habits,
			"candidates": done.candidates, "profiles": done.profiles, "summaries": done.summaries}); err != nil {
		return res, err
	}
	return res, tx.Commit(ctx)
}

func purgeIDs(ctx context.Context, tx pgx.Tx, query string, args ...any) ([]string, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("select rows to purge: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// intervalArg renders a duration as a PostgreSQL interval literal. Passing a
// string keeps the value independent of pgx interval encoding choices.
func intervalArg(d time.Duration) string {
	return fmt.Sprintf("%d seconds", int64(d.Seconds()))
}
