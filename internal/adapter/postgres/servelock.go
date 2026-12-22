package postgres

import (
	"context"
	"fmt"
	"io"

	"github.com/jackc/pgx/v5"
)

// serveLockKey is the advisory lock `onemem serve` holds for its lifetime. It
// is what makes `embed init` safe: DDL must not run under a live server that
// still has the old width cached.
const serveLockKey = "SELECT pg_try_advisory_lock(hashtext('onemem:serve'))"

// AcquireServeLock takes the serve lock on a dedicated connection and returns a
// closer that releases it. A second server on the same database fails fast
// instead of racing the first.
func AcquireServeLock(ctx context.Context, dsn string) (io.Closer, error) {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("serve lock: %w", err)
	}
	var ok bool
	if err := conn.QueryRow(ctx, serveLockKey).Scan(&ok); err != nil {
		_ = conn.Close(ctx)
		return nil, fmt.Errorf("serve lock: %w", err)
	}
	if !ok {
		_ = conn.Close(ctx)
		return nil, fmt.Errorf("another onemem serve already holds the database lock")
	}
	return closerFunc(func() { _ = conn.Close(context.Background()) }), nil
}

// ServeLockHeld probes whether a server holds the lock without taking it.
func ServeLockHeld(ctx context.Context, dsn string) (bool, error) {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return false, err
	}
	defer conn.Close(context.Background())
	var ok bool
	if err := conn.QueryRow(ctx, serveLockKey).Scan(&ok); err != nil {
		return false, err
	}
	if ok {
		// We took it; release immediately and report that it was free.
		_, _ = conn.Exec(ctx, "SELECT pg_advisory_unlock(hashtext('onemem:serve'))")
		return false, nil
	}
	return true, nil
}

type closerFunc func()

func (f closerFunc) Close() error { f(); return nil }
