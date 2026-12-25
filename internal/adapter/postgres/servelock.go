package postgres

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// serveLockKey is the advisory lock `onemem serve` holds for its lifetime. It
// is what makes `embed init` safe: DDL must not run under a live server that
// still has the old width cached.
const serveLockKey = "SELECT pg_try_advisory_lock(hashtext('onemem:serve'))"

// ErrServeLockLost means another server took the lock after this one lost it.
var ErrServeLockLost = errors.New("another onemem serve holds the database lock")

// ServeLock is the lock and the connection it lives on. PostgreSQL releases it
// when that connection ends, so Watch has to run while the server does.
type ServeLock struct {
	dsn  string
	mu   sync.Mutex
	conn *pgx.Conn
	pid  uint32
}

// AcquireServeLock takes the serve lock on a dedicated connection. A second
// server on the same database fails fast instead of racing the first.
func AcquireServeLock(ctx context.Context, dsn string) (*ServeLock, error) {
	l := &ServeLock{dsn: dsn}
	if err := l.take(ctx); err != nil {
		return nil, fmt.Errorf("serve lock: %w", err)
	}
	return l, nil
}

// Close releases the lock.
func (l *ServeLock) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.drop()
	return nil
}

// Watch keeps the lock until ctx ends. A restart of the database or a cut
// connection releases it, so Watch takes it again. It returns ErrServeLockLost
// when another server has it on three checks in a row; while the database cannot
// be reached nobody can take it, and Watch keeps trying.
func (l *ServeLock) Watch(ctx context.Context, every time.Duration) error {
	tick := time.NewTicker(every)
	defer tick.Stop()
	refused := 0
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
		err := l.check(ctx, every)
		switch {
		case ctx.Err() != nil:
			return nil
		case err == nil:
			refused = 0
		case errors.Is(err, ErrServeLockLost):
			if refused++; refused == 3 {
				return ErrServeLockLost
			}
		default:
			slog.Warn("serve lock check failed", "err", err)
		}
	}
}

func (l *ServeLock) check(ctx context.Context, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conn != nil {
		if l.conn.Ping(ctx) == nil {
			return nil
		}
		l.drop()
	}
	if err := l.take(ctx); err != nil {
		return err
	}
	slog.Info("serve lock taken again after its connection was lost")
	return nil
}

func (l *ServeLock) drop() {
	if l.conn == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = l.conn.Close(ctx)
	l.conn = nil
}

func (l *ServeLock) take(ctx context.Context) error {
	conn, err := pgx.Connect(ctx, l.dsn)
	if err != nil {
		return err
	}
	var ok bool
	err = conn.QueryRow(ctx, serveLockKey).Scan(&ok)
	if err == nil && !ok && l.pid != 0 {
		// After a network cut the database may still keep this server's old
		// session, which would hold the lock until its TCP timeout.
		_, err = conn.Exec(ctx, `
			SELECT pg_terminate_backend(l.pid)
			  FROM pg_locks l JOIN pg_stat_activity a ON a.pid = l.pid
			 WHERE l.locktype = 'advisory' AND l.granted AND l.pid = $1 AND a.usename = current_user`, int32(l.pid))
	}
	if err == nil && !ok {
		err = ErrServeLockLost
	}
	if err != nil {
		_ = conn.Close(ctx)
		return err
	}
	l.conn, l.pid = conn, conn.PgConn().PID()
	return nil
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
