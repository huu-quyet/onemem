package stats_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/huu-quyet/onemem/internal/adapter/stats"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

func TestStatsEmptyDatabase(t *testing.T) {
	path := testpg.DSN(t)
	s, err := stats.Postgres(context.Background(), path, "local")
	if err != nil {
		t.Fatal(err)
	}
	if s.Events != 0 || s.Facts != 0 || s.Candidates != 0 || s.OldestUnprocessedEvent != nil {
		t.Fatalf("empty db: %+v", s)
	}
	if s.DBSizeBytes <= 0 {
		t.Fatalf("db size = %d, want > 0", s.DBSizeBytes)
	}
}

func TestStatsUnmigratedDatabaseIsAnError(t *testing.T) {
	if _, err := stats.Postgres(context.Background(), testpg.EmptyDSN(t), "local"); err == nil {
		t.Fatal("stats on a database that was never migrated must fail")
	}
}

// Counters come from rows the server wrote; the oldest unprocessed event moves
// forward once a consolidation job covers it.
func TestStatsCountsAndBacklog(t *testing.T) {
	ctx := context.Background()
	path := testpg.DSN(t)
	db := testpg.SQL(t, path)

	// The migration seeds the embedded tenant and its user.
	var tenant, user string
	if err := db.QueryRow(`SELECT tenant_id, id FROM users LIMIT 1`).Scan(&tenant, &user); err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `INSERT INTO memory_candidates (id, tenant_id, user_id, proposed_kind, payload, dedupe_key, status)
		VALUES ('00000000-0000-7000-8000-0000000000c1', $1, $2, 'fact', '{}', 'k1', 'pending'), ('00000000-0000-7000-8000-0000000000c2', $1, $2, 'fact', '{}', 'k2', 'accepted')`, tenant, user)
	mustExec(t, db, `INSERT INTO consolidation_jobs (id, tenant_id, user_id, trigger, status) VALUES ('00000000-0000-7000-8000-0000000000a1', $1, $2, 'manual', 'queued')`, tenant, user)

	s, err := stats.Postgres(ctx, path, "local")
	if err != nil {
		t.Fatal(err)
	}
	if s.Candidates != 2 || s.ExtractBacklog != 1 || s.ConsolidationBacklog != 1 {
		t.Fatalf("counters: %+v", s)
	}
}

func mustExec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}
