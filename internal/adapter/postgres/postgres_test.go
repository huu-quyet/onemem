package postgres

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/adapter/postgres/migrate"
	"github.com/huu-quyet/onemem/internal/testkit/storetest"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

func TestMigratePostgres(t *testing.T) {
	ctx := context.Background()
	dsn := testpg.DSN(t)

	res, err := migrate.RunPostgres(ctx, dsn)
	if err != nil {
		t.Fatalf("second migration: %v", err)
	}
	if len(res.Applied) != 0 {
		t.Fatalf("second run applied %v, want none", res.Applied)
	}

	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)

	var forced int
	if err := conn.QueryRow(ctx, `
		SELECT count(*) FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'onemem' AND c.relkind = 'r' AND c.relforcerowsecurity`).Scan(&forced); err != nil {
		t.Fatal(err)
	}
	if forced < 20 {
		t.Fatalf("only %d tables force RLS", forced)
	}

	var role string
	if err := conn.QueryRow(ctx, `SELECT rolname FROM pg_roles WHERE rolname = 'onemem_app'`).Scan(&role); err != nil {
		t.Fatalf("onemem_app role: %v", err)
	}
}

func TestMigrateLock(t *testing.T) {
	ctx := context.Background()
	lockDSN := testpg.EmptyDSN(t)

	type result struct {
		applied int
		err     error
	}
	results := make(chan result, 2)
	for i := 0; i < 2; i++ {
		go func() {
			res, err := migrate.RunPostgres(ctx, lockDSN)
			results <- result{applied: len(res.Applied), err: err}
		}()
	}
	total := 0
	for i := 0; i < 2; i++ {
		r := <-results
		if r.err != nil {
			t.Fatalf("concurrent migrate: %v", r.err)
		}
		total += r.applied
	}
	files, err := migrate.Files()
	if err != nil {
		t.Fatal(err)
	}
	if total != len(files) {
		t.Fatalf("applied %d migrations across two runners, want %d", total, len(files))
	}
}

func TestStoreContract(t *testing.T) {
	storetest.Run(t, func(t *testing.T) storetest.Store { return openTestStore(t, testpg.DSN(t)) })
}

func openTestStore(t *testing.T, dsn string) *Store {
	t.Helper()
	st, err := Open(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(st.Close)
	return st
}

// A fresh hub carries no host preference: agents register on their first event.
func TestFreshDatabaseHasNoHarnessAgents(t *testing.T) {
	var n int
	if err := testpg.SQL(t, testpg.DSN(t)).QueryRow(`SELECT count(*) FROM agents`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("fresh database has %d agents, want none", n)
	}
}
