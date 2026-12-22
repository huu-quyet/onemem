package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
)

// LookupIdempotency returns the unexpired record for the key under the tenant's
// RLS context.
func (s *Store) LookupIdempotency(ctx context.Context, scope domain.Scope, endpoint, key string) (domain.IdempotencyRecord, bool, error) {
	var rec domain.IdempotencyRecord
	var found bool
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		var body string
		err := tx.QueryRow(ctx, `
			SELECT request_sha256, response_status, response_body FROM onemem.idempotency_keys
			 WHERE tenant_id = $1 AND endpoint = $2 AND key = $3 AND expires_at > now()`,
			scope.TenantID, endpoint, key).Scan(&rec.RequestSHA256, &rec.Status, &body)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		rec.Body = []byte(body)
		found = true
		return nil
	})
	return rec, found, err
}

// SaveIdempotency stores rec for ttl and drops this tenant's expired rows.
func (s *Store) SaveIdempotency(ctx context.Context, scope domain.Scope, endpoint, key string, rec domain.IdempotencyRecord, ttl time.Duration) error {
	return s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx,
			`DELETE FROM onemem.idempotency_keys WHERE tenant_id = $1 AND expires_at <= now()`, scope.TenantID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO onemem.idempotency_keys (tenant_id, endpoint, key, request_sha256, response_status, response_body, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6, now() + $7 * interval '1 second')
			ON CONFLICT (tenant_id, endpoint, key) DO NOTHING`,
			scope.TenantID, endpoint, key, rec.RequestSHA256, rec.Status, string(rec.Body), ttl.Seconds())
		return err
	})
}
