// Package postgres stores every kind of memory on PostgreSQL 16 + pgvector. Its
// contract is checked by internal/testkit/storetest.
package postgres

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/huu-quyet/onemem/internal/adapter/postgres/migrate"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/platform/crypto"
)

// Store is a tenant-isolated PostgreSQL store. Connections run as the
// non-login onemem_app role so RLS is always enforced.
type Store struct {
	pool    *pgxpool.Pool
	keyring *crypto.Keyring
	// external is the vector copy in use; nil means pgvector.
	external atomic.Pointer[externalIndex]
}

// EnableEncryption seals non-indexed blobs (event extra) with the given
// keyring. Indexed content and FTS columns always stay plaintext.
func (s *Store) EnableEncryption(k *crypto.Keyring) { s.keyring = k }

// Open connects and verifies the database. Migrations must already have run.
func Open(ctx context.Context, dsn string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse postgres dsn: %w", err)
	}
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
		if _, err := c.Exec(ctx, "SET ROLE onemem_app"); err != nil {
			return fmt.Errorf("set role onemem_app (did migrations run?): %w", err)
		}
		return nil
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return &Store{pool: pool}, nil
}

func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// SchemaVersion is the highest version reachable from 1 without a gap. A
// database missing a migration in the middle of the range reads as stale even
// when it carries a newer version.
func (s *Store) SchemaVersion(ctx context.Context) (int, error) {
	rows, err := s.pool.Query(ctx, `SELECT version, coalesce(checksum, '') FROM onemem.schema_migrations ORDER BY version`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var applied []migrate.AppliedMigration
	for rows.Next() {
		var a migrate.AppliedMigration
		if err := rows.Scan(&a.Version, &a.Checksum); err != nil {
			return 0, err
		}
		applied = append(applied, a)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	return migrate.ContiguousTop(applied), nil
}

func (s *Store) Close() { s.pool.Close() }

// withTenant runs fn in a transaction whose onemem.tenant_id and onemem.groups
// GUCs are set locally. RLS policies read the first for every statement; registry
// reads take the asserted groups of the caller from the second.
func (s *Store) withTenant(ctx context.Context, scope domain.Scope, fn func(pgx.Tx) error) error {
	if scope.TenantID == "" {
		return errors.New("store: empty tenant scope")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT set_config('onemem.tenant_id', $1, true), set_config('onemem.groups', $2, true)",
		scope.TenantID, string(scope.Groups)); err != nil {
		return fmt.Errorf("set tenant context: %w", err)
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// mapError converts trigger-raised SQLSTATE 23505/23503 into store sentinels.
func mapError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "23505":
			if pgErr.Message == "seq_conflict" {
				return domain.ErrSeqConflict
			}
		case "23503":
			if pgErr.Message == "unknown_session" {
				return domain.ErrUnknownSession
			}
		}
	}
	return err
}
