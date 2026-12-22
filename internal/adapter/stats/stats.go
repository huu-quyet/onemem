// Package stats reads the counters `onemem stats` prints (operations §7.3).
// It reads the database directly and never returns memory content.
package stats

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Stats is one tenant's snapshot.
//
// OldestUnprocessedEvent is the oldest event received after the last finished
// consolidation job; with no finished job it is the oldest event, so a hub whose
// extractor never ran shows how far behind it is rather than hiding it.
type Stats struct {
	Tenant                 string     `json:"tenant,omitempty"`
	Sessions               int64      `json:"sessions"`
	Events                 int64      `json:"events"`
	Facts                  int64      `json:"facts"`
	Candidates             int64      `json:"candidates"`
	OldestUnprocessedEvent *time.Time `json:"oldest_unprocessed_event,omitempty"`
	ExtractBacklog         int64      `json:"extract_backlog"`
	ConsolidationBacklog   int64      `json:"consolidation_backlog"`
	DBSizeBytes            int64      `json:"db_size_bytes"`
}

// Postgres reads one tenant. Row-level security is FORCEd, so even the owner
// sees nothing without the tenant context; the tenant is therefore required.
func Postgres(ctx context.Context, dsn, tenantSlug string) (Stats, error) {
	if tenantSlug == "" {
		return Stats{}, errors.New("--tenant is required in PostgreSQL mode: tables are row-level secured per tenant")
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return Stats{}, fmt.Errorf("connect: %w", err)
	}
	defer conn.Close(ctx)

	tx, err := conn.Begin(ctx)
	if err != nil {
		return Stats{}, err
	}
	defer tx.Rollback(ctx)

	// The documented serving login is NOINHERIT: it holds no privilege until it
	// switches role. The application role also puts the counts under RLS.
	if _, err := tx.Exec(ctx, `SET LOCAL ROLE onemem_app`); err != nil {
		return Stats{}, fmt.Errorf("set role onemem_app: %w", err)
	}
	var resolved *string
	err = tx.QueryRow(ctx, `SELECT onemem.resolve_tenant_slug($1)::text`, tenantSlug).Scan(&resolved)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && resolved == nil) {
		return Stats{}, fmt.Errorf("tenant %q not found", tenantSlug)
	}
	if err != nil {
		return Stats{}, err
	}
	tenantID := *resolved
	if _, err := tx.Exec(ctx, `SELECT set_config('onemem.tenant_id', $1, true)`, tenantID); err != nil {
		return Stats{}, fmt.Errorf("set tenant context: %w", err)
	}

	s := Stats{Tenant: tenantSlug}
	counts := []struct {
		dst *int64
		q   string
	}{
		{&s.Sessions, `SELECT count(*) FROM onemem.sessions WHERE tenant_id = $1`},
		{&s.Events, `SELECT count(*) FROM onemem.events WHERE tenant_id = $1`},
		{&s.Facts, `SELECT count(*) FROM onemem.memory_facts WHERE tenant_id = $1 AND tx_to IS NULL AND valid_to IS NULL`},
		{&s.Candidates, `SELECT count(*) FROM onemem.memory_candidates WHERE tenant_id = $1`},
		{&s.ExtractBacklog, `SELECT count(*) FROM onemem.memory_candidates WHERE tenant_id = $1 AND status = 'pending'`},
		{&s.ConsolidationBacklog, `SELECT count(*) FROM onemem.consolidation_jobs WHERE tenant_id = $1 AND status IN ('queued','running')`},
	}
	for _, c := range counts {
		if err := tx.QueryRow(ctx, c.q, tenantID).Scan(c.dst); err != nil {
			return Stats{}, fmt.Errorf("stats: %w", err)
		}
	}
	if err := tx.QueryRow(ctx, `SELECT pg_database_size(current_database())`).Scan(&s.DBSizeBytes); err != nil {
		return Stats{}, fmt.Errorf("stats: %w", err)
	}
	var oldest *time.Time
	if err := tx.QueryRow(ctx, `
		SELECT min(received_at) FROM onemem.events
		 WHERE tenant_id = $1 AND received_at > coalesce(
		       (SELECT max(coalesce(window_end, finished_at)) FROM onemem.consolidation_jobs
		         WHERE tenant_id = $1 AND status = 'done'),
		       '-infinity'::timestamptz)`, tenantID).Scan(&oldest); err != nil {
		return Stats{}, fmt.Errorf("stats: %w", err)
	}
	s.OldestUnprocessedEvent = oldest
	return s, nil
}
