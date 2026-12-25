package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
)

// LookupIdempotency returns the user's unexpired record for the key. Keys are
// per user: two users of one tenant may pick the same one, and a replay would
// answer the second with the first one's receipt.
func (s *Store) LookupIdempotency(ctx context.Context, scope domain.Scope, endpoint, key string) (domain.IdempotencyRecord, bool, error) {
	var rec domain.IdempotencyRecord
	var found bool
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		var body string
		err := tx.QueryRow(ctx, `
			SELECT request_sha256, response_status, response_body FROM onemem.idempotency_keys
			 WHERE tenant_id = $1 AND user_id = $2 AND endpoint = $3 AND key = $4 AND expires_at > now()`,
			scope.TenantID, scope.UserID, endpoint, key).Scan(&rec.RequestSHA256, &rec.Status, &body)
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
			INSERT INTO onemem.idempotency_keys (tenant_id, user_id, endpoint, key, request_sha256, response_status, response_body, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, now() + $8 * interval '1 second')
			ON CONFLICT (tenant_id, user_id, endpoint, key) DO NOTHING`,
			scope.TenantID, scope.UserID, endpoint, key, rec.RequestSHA256, rec.Status, string(rec.Body), ttl.Seconds())
		return err
	})
}
