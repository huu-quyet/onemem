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

var (
	// ErrNotService means the caller is not an enabled service principal.
	ErrNotService = errors.New("identity is not a service principal")
	// ErrUnknownUser means no user has this name, and none was to be created.
	ErrUnknownUser = errors.New("no such user")
	// ErrDisabled means the user exists and may not be used.
	ErrDisabled = errors.New("identity is disabled")
)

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

// JITRef is the external_ref of a user made on first login (jit_provision). The
// issuer is part of it, so two issuers with the same subject never share a user.
func JITRef(issuer, subject string) string { return issuer + "#" + subject }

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
