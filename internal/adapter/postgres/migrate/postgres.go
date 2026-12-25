package migrate

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type pgDB struct{ conn *pgx.Conn }

// RunPostgres applies migrations using an owner connection. It does not use
// the application pool: the pool runs as onemem_app and cannot run DDL.
func RunPostgres(ctx context.Context, dsn string) (Result, error) {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return Result{}, fmt.Errorf("connect postgres: %w", err)
	}
	defer conn.Close(ctx)

	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock(hashtext('onemem:migrate'))"); err != nil {
		return Result{}, fmt.Errorf("acquire migration lock: %w", err)
	}
	defer func() {
		_, _ = conn.Exec(context.Background(), "SELECT pg_advisory_unlock(hashtext('onemem:migrate'))")
	}()

	return Run(ctx, &pgDB{conn: conn})
}

func (d *pgDB) Applied(ctx context.Context) ([]AppliedMigration, error) {
	var table *string
	if err := d.conn.QueryRow(ctx, "SELECT to_regclass('onemem.schema_migrations')::text").Scan(&table); err != nil {
		return nil, err
	}
	if table == nil {
		return nil, nil
	}
	rows, err := d.conn.Query(ctx, "SELECT version, coalesce(checksum, '') FROM onemem.schema_migrations ORDER BY version")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AppliedMigration
	for rows.Next() {
		var a AppliedMigration
		if err := rows.Scan(&a.Version, &a.Checksum); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (d *pgDB) Apply(ctx context.Context, f File) error {
	tx, err := d.conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, f.Body); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Hint != "" {
			return fmt.Errorf("%w. %s", err, pgErr.Hint)
		}
		return err
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO onemem.schema_migrations (version, checksum)
		 VALUES ($1, $2)`, f.Version, f.Checksum); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
