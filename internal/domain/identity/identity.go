// Package identity resolves tenants, users, links and API tokens.
//
// Resolution runs before any tenant-scoped memory query. On PostgreSQL the
// implementation calls security-definer functions: the app role has no
// privileges on the link/token tables, so identity never depends on RLS.
package identity

import (
	"context"
	"errors"
	"time"
)

// ErrNotFound means the identity does not exist (or is disabled).
var ErrNotFound = errors.New("identity not found")

// ErrConflict means a unique constraint raced; retrying once is safe.
var ErrConflict = errors.New("identity conflict")

// Token is one API token, resolved by prefix.
type Token struct {
	ID             string
	TenantID       string
	UserID         string
	Hash           []byte
	Scopes         []string
	Expires        *time.Time
	Revoked        *time.Time
	TenantDisabled bool
	UserDisabled   bool
}

// Link is a resolved issuer link chain. Disabled flags are reported instead of
// hidden so the authenticator can return tenant_disabled/user_disabled.
type Link struct {
	TenantID       string
	UserID         string
	TenantDisabled bool
	UserDisabled   bool
}

// Directory resolves identities for the configured auth mode.
type Directory interface {
	TenantBySlug(ctx context.Context, slug string) (string, error)
	UserByExternalRef(ctx context.Context, tenantID, ref string) (string, error)
	// Links returns identity.ErrNotFound when no link exists yet.
	Links(ctx context.Context, issuer, tenantExternal, sub string) (Link, error)
	// JIT provisions the tenant/user/link chain for a first-seen identity.
	JIT(ctx context.Context, issuer, tenantExternal, sub string) (tenantID, userID string, err error)
	TokenByPrefix(ctx context.Context, prefix string) (Token, error)
	TouchToken(ctx context.Context, tokenID string) error
}
