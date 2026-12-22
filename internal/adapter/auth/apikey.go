package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/huu-quyet/onemem/internal/domain/identity"
	"github.com/huu-quyet/onemem/internal/platform/config"
)

// APIKeyPrefixLen is the stored, non-secret prefix length (D7).
const APIKeyPrefixLen = 10

type apiKeyAuth struct {
	dir     identity.Directory
	unknown *negativePrefixCache
	gate    lookupGate
}

// NewAPIKey returns the hub-managed authenticator: opaque bearer keys that are
// looked up by prefix and verified with a constant-time SHA-256 comparison.
// Unknown prefixes are remembered briefly and lookups are bounded, so a flood
// of invalid keys cannot turn into an unbounded stream of database queries.
func NewAPIKey(dir identity.Directory) (Authenticator, error) {
	return newAPIKey(dir, time.Now)
}

func newAPIKey(dir identity.Directory, now func() time.Time) (*apiKeyAuth, error) {
	if dir == nil {
		return nil, fmt.Errorf("hub-managed: identity directory is required")
	}
	return &apiKeyAuth{
		dir:     dir,
		unknown: newNegativePrefixCache(now),
		gate:    newLookupGate(maxConcurrentKeyLookups),
	}, nil
}

// lookup resolves a prefix through the negative cache and the lookup gate.
func (a *apiKeyAuth) lookup(ctx context.Context, prefix string) (identity.Token, error) {
	if a.unknown.has(prefix) {
		return identity.Token{}, identity.ErrNotFound
	}
	if err := a.gate.acquire(ctx); err != nil {
		return identity.Token{}, fmt.Errorf("wait for token lookup: %w", err)
	}
	tok, err := a.dir.TokenByPrefix(ctx, prefix)
	a.gate.release()
	if errors.Is(err, identity.ErrNotFound) {
		a.unknown.add(prefix)
	}
	return tok, err
}

func (a *apiKeyAuth) Authenticate(ctx context.Context, r *http.Request) (Principal, error) {
	raw, ok := bearerToken(r)
	if !ok {
		return Principal{}, Unauthenticated("missing bearer token")
	}
	if !strings.HasPrefix(raw, "om_") || len(raw) < APIKeyPrefixLen {
		return Principal{}, Unauthenticated("invalid api key")
	}
	prefix := raw[:APIKeyPrefixLen]
	tok, err := a.lookup(ctx, prefix)
	if err != nil {
		if errors.Is(err, identity.ErrNotFound) {
			return Principal{}, Unauthenticated("invalid api key")
		}
		return Principal{}, fmt.Errorf("resolve token: %w", err)
	}
	sum := sha256.Sum256([]byte(raw))
	if subtle.ConstantTimeCompare(sum[:], tok.Hash) != 1 {
		return Principal{}, Unauthenticated("invalid api key")
	}
	if tok.Revoked != nil {
		return Principal{}, TokenRevoked()
	}
	if tok.Expires != nil && !tok.Expires.After(time.Now()) {
		return Principal{}, TokenExpired()
	}
	if tok.TenantDisabled {
		return Principal{}, TenantDisabled()
	}
	if tok.UserDisabled {
		return Principal{}, UserDisabled()
	}
	if err := a.dir.TouchToken(ctx, tok.ID); err != nil {
		slog.Warn("token touch failed", "token_id", tok.ID, "error", err)
	}
	return Principal{
		TenantID: tok.TenantID,
		UserID:   tok.UserID,
		Scopes:   tok.Scopes,
		Mode:     config.ModeHubManaged,
		TokenID:  tok.ID,
	}, nil
}
