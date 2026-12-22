package postgres

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Admin runs identity administration as the database owner. The app role has
// no privileges on tenants/users/tokens, so CLI commands use this connection.
type Admin struct {
	conn *pgx.Conn
}

// OpenAdmin connects with the owner DSN. The caller must already have migrated.
func OpenAdmin(ctx context.Context, dsn string) (*Admin, error) {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("admin connect: %w", err)
	}
	return &Admin{conn: conn}, nil
}

// Close releases the connection.
func (a *Admin) Close(ctx context.Context) { _ = a.conn.Close(ctx) }

// CreateTenant inserts a tenant by slug.
func (a *Admin) CreateTenant(ctx context.Context, slug, name string) (string, error) {
	id := uuid.Must(uuid.NewV7()).String()
	_, err := a.conn.Exec(ctx,
		"INSERT INTO onemem.tenants (id, slug, name) VALUES ($1, $2, $3)", id, slug, name)
	if err != nil {
		return "", fmt.Errorf("create tenant: %w", err)
	}
	return id, nil
}

// DisableTenant sets disabled_at, revoking all access for the tenant.
func (a *Admin) DisableTenant(ctx context.Context, slug string) error {
	tag, err := a.conn.Exec(ctx,
		"UPDATE onemem.tenants SET disabled_at = now() WHERE slug = $1 AND disabled_at IS NULL", slug)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("tenant %q not found or already disabled", slug)
	}
	return nil
}

// CreateUser inserts a user in a tenant.
func (a *Admin) CreateUser(ctx context.Context, tenantSlug, externalRef, name string) (string, error) {
	return a.CreateUserKind(ctx, tenantSlug, externalRef, name, "user")
}

// CreateUserKind inserts a user or a service principal. Service principals are
// machine identities: SCIM never manages them.
func (a *Admin) CreateUserKind(ctx context.Context, tenantSlug, externalRef, name, kind string) (string, error) {
	if kind == "" {
		kind = "user"
	}
	if kind != "user" && kind != "service" {
		return "", fmt.Errorf("user kind %q is not supported", kind)
	}
	var tenantID string
	if err := a.conn.QueryRow(ctx,
		"SELECT id::text FROM onemem.tenants WHERE slug = $1", tenantSlug).Scan(&tenantID); err != nil {
		return "", fmt.Errorf("tenant %q: %w", tenantSlug, err)
	}
	id := uuid.Must(uuid.NewV7()).String()
	_, err := a.conn.Exec(ctx,
		"INSERT INTO onemem.users (id, tenant_id, external_ref, display_name, kind) VALUES ($1,$2,$3,$4,$5)",
		id, tenantID, externalRef, name, kind)
	if err != nil {
		return "", fmt.Errorf("create user: %w", err)
	}
	return id, nil
}

// RenameTenant changes a tenant slug. The uuid, and therefore every row that
// references the tenant, stays the same; only the human-facing handle moves.
func (a *Admin) RenameTenant(ctx context.Context, oldSlug, newSlug string) error {
	tx, err := a.conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var tenantID string
	if err := tx.QueryRow(ctx,
		"SELECT id::text FROM onemem.tenants WHERE slug = $1", oldSlug).Scan(&tenantID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("tenant %q not found", oldSlug)
		}
		return err
	}
	if _, err := tx.Exec(ctx,
		"UPDATE onemem.tenants SET slug = $2 WHERE slug = $1", oldSlug, newSlug); err != nil {
		return fmt.Errorf("rename tenant: %w", err)
	}
	if err := appendAuditTx(ctx, tx, tenantID, "system", "cli", "tenant.rename", "tenant", newSlug,
		map[string]any{"old_slug": oldSlug, "new_slug": newSlug}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ImportTenant creates a tenant and its first user under caller-chosen ids and
// links the tenant to an external identity.
func (a *Admin) ImportTenant(ctx context.Context, tenantID, slug, name, userID, userRef, issuer, tenantExternal string) error {
	tx, err := a.conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `
		INSERT INTO onemem.tenants (id, slug, name) VALUES ($1,$2,$3)
		ON CONFLICT (slug) DO NOTHING`, tenantID, slug, name); err != nil {
		return fmt.Errorf("import tenant: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO onemem.tenant_links (issuer, external_id, tenant_id) VALUES ($1,$2,$3)
		ON CONFLICT (issuer, external_id) DO NOTHING`, issuer, tenantExternal, tenantID); err != nil {
		return fmt.Errorf("import tenant link: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO onemem.users (id, tenant_id, external_ref, display_name) VALUES ($1,$2,$3,$4)
		ON CONFLICT (tenant_id, external_ref) WHERE external_ref IS NOT NULL DO NOTHING`,
		userID, tenantID, userRef, userRef); err != nil {
		return fmt.Errorf("import user: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO onemem.user_links (tenant_id, issuer, external_id, user_id) VALUES ($1,$2,$3,$4)
		ON CONFLICT (tenant_id, issuer, external_id) DO NOTHING`, tenantID, issuer, userRef, userID); err != nil {
		return fmt.Errorf("import user link: %w", err)
	}
	if err := appendAuditTx(ctx, tx, tenantID, "system", "cli", "tenant.import", "tenant", slug,
		map[string]any{"issuer": issuer, "tenant_external": tenantExternal}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// DisableUser sets disabled_at for a user.
func (a *Admin) DisableUser(ctx context.Context, tenantSlug, externalRef string) error {
	tag, err := a.conn.Exec(ctx, `
		UPDATE onemem.users SET disabled_at = now()
		 WHERE external_ref = $1 AND disabled_at IS NULL
		   AND tenant_id = (SELECT id FROM onemem.tenants WHERE slug = $2)`,
		externalRef, tenantSlug)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("user %q not found in tenant %q", externalRef, tenantSlug)
	}
	return nil
}

// CreateToken creates an opaque API key, returning the plaintext once.
func (a *Admin) CreateToken(ctx context.Context, tenantSlug, userRef, name string, scopes []string, ttl time.Duration) (token, prefix, id string, err error) {
	var tenantID, userID string
	err = a.conn.QueryRow(ctx, `
		SELECT u.tenant_id::text, u.id::text
		  FROM onemem.users u
		  JOIN onemem.tenants t ON t.id = u.tenant_id
		 WHERE t.slug = $1 AND u.external_ref = $2`, tenantSlug, userRef).Scan(&tenantID, &userID)
	if err != nil {
		return "", "", "", fmt.Errorf("resolve user: %w", err)
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", "", "", err
	}
	token = "om_" + base64.RawURLEncoding.EncodeToString(buf)
	prefix = token[:10]
	sum := sha256.Sum256([]byte(token))
	id = uuid.Must(uuid.NewV7()).String()
	var expires *time.Time
	if ttl > 0 {
		t := time.Now().Add(ttl)
		expires = &t
	}
	_, err = a.conn.Exec(ctx, `
		INSERT INTO onemem.api_tokens (id, tenant_id, user_id, name, prefix, token_hash, scopes, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		id, tenantID, userID, name, prefix, sum[:], scopes, expires)
	if err != nil {
		return "", "", "", fmt.Errorf("create token: %w", err)
	}
	return token, prefix, id, nil
}

// RotateToken issues a replacement API key for an existing prefix with the same
// user and scopes. The old key stays valid until the overlap window ends, so a
// caller can switch credentials without a failed request; with a non-positive
// overlap it is revoked immediately. The rotation is audited.
func (a *Admin) RotateToken(ctx context.Context, prefix string, overlap, ttl time.Duration) (token, newPrefix, id string, oldExpires *time.Time, err error) {
	tx, err := a.conn.Begin(ctx)
	if err != nil {
		return "", "", "", nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var tenantID, userID, name string
	var scopes []string
	var expires, revoked *time.Time
	err = tx.QueryRow(ctx, `
		SELECT tenant_id::text, user_id::text, name, scopes, expires_at, revoked_at
		  FROM onemem.api_tokens
		 WHERE prefix = $1
		 FOR UPDATE`, prefix).Scan(&tenantID, &userID, &name, &scopes, &expires, &revoked)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", "", "", nil, fmt.Errorf("token %q not found", prefix)
		}
		return "", "", "", nil, fmt.Errorf("load token: %w", err)
	}
	if revoked != nil {
		return "", "", "", nil, fmt.Errorf("token %q is already revoked", prefix)
	}

	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", "", "", nil, err
	}
	token = "om_" + base64.RawURLEncoding.EncodeToString(buf)
	newPrefix = token[:10]
	sum := sha256.Sum256([]byte(token))
	id = uuid.Must(uuid.NewV7()).String()
	var newExpires *time.Time
	if ttl > 0 {
		t := time.Now().Add(ttl)
		newExpires = &t
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO onemem.api_tokens (id, tenant_id, user_id, name, prefix, token_hash, scopes, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		id, tenantID, userID, name, newPrefix, sum[:], scopes, newExpires); err != nil {
		return "", "", "", nil, fmt.Errorf("create token: %w", err)
	}

	now := time.Now()
	if overlap > 0 {
		cutoff := now.Add(overlap)
		if expires == nil || expires.After(cutoff) {
			expires = &cutoff
		}
		if _, err := tx.Exec(ctx,
			"UPDATE onemem.api_tokens SET expires_at = $2 WHERE prefix = $1", prefix, expires); err != nil {
			return "", "", "", nil, fmt.Errorf("shorten old token: %w", err)
		}
		oldExpires = expires
	} else {
		if _, err := tx.Exec(ctx,
			"UPDATE onemem.api_tokens SET revoked_at = now() WHERE prefix = $1", prefix); err != nil {
			return "", "", "", nil, fmt.Errorf("revoke old token: %w", err)
		}
	}

	if err := appendAuditTx(ctx, tx, tenantID, "system", "cli", "token.rotate", "api_token", newPrefix,
		map[string]any{"old_prefix": prefix, "overlap_seconds": int(overlap.Seconds())}); err != nil {
		return "", "", "", nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", "", "", nil, err
	}
	return token, newPrefix, id, oldExpires, nil
}

// RevokeToken revokes by prefix.
func (a *Admin) RevokeToken(ctx context.Context, prefix string) error {
	tag, err := a.conn.Exec(ctx,
		"UPDATE onemem.api_tokens SET revoked_at = now() WHERE prefix = $1 AND revoked_at IS NULL", prefix)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errors.New("token not found or already revoked")
	}
	return nil
}

// TokenRow is one row of `onemem token list`.
type TokenRow struct {
	Prefix    string
	Name      string
	Scopes    []string
	CreatedAt time.Time
	ExpiresAt *time.Time
	RevokedAt *time.Time
	LastUsed  *time.Time
}

// ListTokens lists tokens for a tenant.
func (a *Admin) ListTokens(ctx context.Context, tenantSlug string) ([]TokenRow, error) {
	rows, err := a.conn.Query(ctx, `
		SELECT tok.prefix, tok.name, tok.scopes, tok.created_at, tok.expires_at, tok.revoked_at, tok.last_used_at
		  FROM onemem.api_tokens tok
		  JOIN onemem.tenants t ON t.id = tok.tenant_id
		 WHERE t.slug = $1
		 ORDER BY tok.created_at DESC`, tenantSlug)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TokenRow
	for rows.Next() {
		var r TokenRow
		if err := rows.Scan(&r.Prefix, &r.Name, &r.Scopes, &r.CreatedAt, &r.ExpiresAt, &r.RevokedAt, &r.LastUsed); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
