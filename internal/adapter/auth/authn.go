// Package auth resolves an authenticated principal for a request.
package auth

import (
	"context"
	"fmt"
	"net/http"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/identity"
	"github.com/huu-quyet/onemem/internal/platform/config"
)

// Principal is the resolved identity. Memory queries never take tenant or user
// from the request body.
type Principal struct {
	TenantID string
	UserID   string
	AgentID  string
	Scopes   []string
	Mode     config.Mode
	TokenID  string
	// ServiceID is the service principal acting for UserID; empty when the user
	// presented the credential.
	ServiceID string
	// Groups are the groups of UserID that the credential vouches for: a claim of
	// the JWT, or the header of a service that acts for the user.
	Groups domain.GroupRefs
}

// HasScope reports whether the principal holds a scope.
func (p Principal) HasScope(scope string) bool {
	for _, s := range p.Scopes {
		if s == scope || s == "memory.admin" {
			return true
		}
	}
	return false
}

// Authenticator resolves a principal from a request. It must fail closed.
type Authenticator interface {
	Authenticate(ctx context.Context, r *http.Request) (Principal, error)
}

// HealthReporter is implemented by an authenticator whose credential source
// can degrade while the process runs (a remote JWKS whose refresh fails).
// Readiness reports it; a nil error means the source is usable.
type HealthReporter interface {
	Health() error
}

type ctxKey struct{}

// WithPrincipal stores the principal in the request context.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, ctxKey{}, p)
}

// FromContext returns the principal set by the auth middleware.
func FromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(ctxKey{}).(Principal)
	return p, ok
}

// Seed identities created by the canonical schema.
const (
	SeedTenantID = "00000000-0000-0000-0000-000000000001"
	SeedUserID   = "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c02"
)

// Embedded resolves the single local tenant/user at startup. Embedded mode has
// no credential: the process runs for that identity only.
func Embedded(ctx context.Context, dir identity.Directory, tenantSlug, userRef string) (Authenticator, error) {
	if tenantSlug == "" {
		tenantSlug = "local"
	}
	if userRef == "" {
		userRef = "local"
	}
	tenantID, err := dir.TenantBySlug(ctx, tenantSlug)
	if err != nil {
		return nil, fmt.Errorf("resolve tenant %q: %w", tenantSlug, err)
	}
	userID, err := dir.UserByExternalRef(ctx, tenantID, userRef)
	if err != nil {
		return nil, fmt.Errorf("resolve user %q: %w", userRef, err)
	}
	return embeddedAuth{principal: Principal{
		TenantID: tenantID,
		UserID:   userID,
		Mode:     config.ModeEmbedded,
		Scopes:   []string{"memory.read", "memory.write", "memory.forget", "memory.curate", "memory.share"},
	}}, nil
}

type embeddedAuth struct{ principal Principal }

func (a embeddedAuth) Authenticate(context.Context, *http.Request) (Principal, error) {
	return a.principal, nil
}
