package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/huu-quyet/onemem/internal/domain/identity"
)

// TenantBySlug resolves an enabled tenant through the security-definer helper.
func (s *Store) TenantBySlug(ctx context.Context, slug string) (string, error) {
	var id *string
	err := s.pool.QueryRow(ctx, "SELECT onemem.resolve_tenant_slug($1)::text", slug).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && id == nil) {
		return "", identity.ErrNotFound
	}
	if err != nil {
		return "", err
	}
	return *id, nil
}

// UserByExternalRef resolves an enabled user in a tenant.
func (s *Store) UserByExternalRef(ctx context.Context, tenantID, ref string) (string, error) {
	var id *string
	err := s.pool.QueryRow(ctx, "SELECT onemem.resolve_user_ref($1, $2)::text", tenantID, ref).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && id == nil) {
		return "", identity.ErrNotFound
	}
	if err != nil {
		return "", err
	}
	return *id, nil
}

// Links resolves an existing issuer link chain, including disabled flags.
func (s *Store) Links(ctx context.Context, issuer, tenantExternal, sub string) (identity.Link, error) {
	var l identity.Link
	err := s.pool.QueryRow(ctx,
		"SELECT tenant_id::text, user_id::text, tenant_disabled, user_disabled FROM onemem.resolve_links($1, $2, $3)",
		issuer, tenantExternal, sub).Scan(&l.TenantID, &l.UserID, &l.TenantDisabled, &l.UserDisabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return identity.Link{}, identity.ErrNotFound
	}
	if err != nil {
		return identity.Link{}, err
	}
	return l, nil
}

// JIT provisions the tenant/user chain on first sight of an issuer identity.
func (s *Store) JIT(ctx context.Context, issuer, tenantExternal, sub string) (string, string, error) {
	if issuer == "" || tenantExternal == "" || sub == "" {
		return "", "", identity.ErrNotFound
	}
	sum := sha256.Sum256([]byte(issuer + "\x00" + tenantExternal))
	slug := "ext-" + hex.EncodeToString(sum[:8])
	tenantID := uuid.Must(uuid.NewV7()).String()
	userID := uuid.Must(uuid.NewV7()).String()
	var gotTenant, gotUser string
	err := s.pool.QueryRow(ctx,
		"SELECT out_tenant::text, out_user::text FROM onemem.jit_provision($1,$2,$3,$4,$5,$6,$7)",
		issuer, tenantExternal, sub, tenantID, userID, slug, tenantExternal,
	).Scan(&gotTenant, &gotUser)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return "", "", identity.ErrConflict
		}
		return "", "", fmt.Errorf("jit provision: %w", err)
	}
	return gotTenant, gotUser, nil
}

// TokenByPrefix resolves a token row, including its hash for constant-time
// comparison and disabled-state flags.
func (s *Store) TokenByPrefix(ctx context.Context, prefix string) (identity.Token, error) {
	var t identity.Token
	err := s.pool.QueryRow(ctx,
		`SELECT token_id::text, tenant_id::text, user_id::text, token_hash, scopes,
		        expires_at, revoked_at, tenant_disabled, user_disabled
		   FROM onemem.resolve_token($1, ''::bytea)`, prefix,
	).Scan(&t.ID, &t.TenantID, &t.UserID, &t.Hash, &t.Scopes, &t.Expires, &t.Revoked,
		&t.TenantDisabled, &t.UserDisabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return identity.Token{}, identity.ErrNotFound
	}
	if err != nil {
		return identity.Token{}, err
	}
	return t, nil
}

// TouchToken records last_used_at; failures must not fail a request.
func (s *Store) TouchToken(ctx context.Context, tokenID string) error {
	_, err := s.pool.Exec(ctx, "SELECT onemem.touch_token($1)", tokenID)
	return err
}

var _ identity.Directory = (*Store)(nil)
