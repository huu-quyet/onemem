package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// The lock lives on one connection. Losing that connection must neither leave a
// server running without the lock nor stop one that nobody replaced.
func TestServeLockSurvivesALostConnection(t *testing.T) {
	ctx := context.Background()
	dsn := testpg.DSN(t)
	lock, err := AcquireServeLock(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	cut := func(pid uint32) {
		t.Helper()
		if _, err := admin.Exec(ctx, "SELECT pg_terminate_backend($1)", int32(pid)); err != nil {
			t.Fatal(err)
		}
	}

	first := lock.pid
	cut(first)
	if err := lock.check(ctx, 5*time.Second); err != nil {
		t.Fatalf("the lock was not taken again: %v", err)
	}
	if held, err := ServeLockHeld(ctx, dsn); err != nil || !held || lock.pid == first {
		t.Fatalf("held %v, %v, session %d", held, err, lock.pid)
	}

	// Another server waits for the lock and gets it when the connection is cut.
	other, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close(ctx)
	got := make(chan error, 1)
	go func() {
		_, err := other.Exec(ctx, "SELECT pg_advisory_lock(hashtext('onemem:serve'))")
		got <- err
	}()
	for waiting := 0; waiting == 0; {
		if err := admin.QueryRow(ctx, "SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted AND pid = $1", int32(other.PgConn().PID())).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	cut(lock.pid)
	if err := <-got; err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := lock.Watch(wctx, 100*time.Millisecond); !errors.Is(err, ErrServeLockLost) {
		t.Fatalf("watch = %v, want ErrServeLockLost", err)
	}
}
