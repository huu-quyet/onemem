package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/identity"
	"github.com/huu-quyet/onemem/internal/platform/config"
)

// FederatedConfig configures bearer-JWT authentication against one or more
// issuers. Issuer accepts a comma-separated list; the token's own iss claim
// selects both the key set that verifies it and the link namespace it
// resolves in.
type FederatedConfig struct {
	Issuer       string
	Audience     string
	TenantClaim  string
	SubjectClaim string
	JIT          bool
	// TenantRegex, when set, is the only shape of tenant external id that JIT
	// may provision.
	TenantRegex *regexp.Regexp
	// GroupsClaim names the claim that lists the groups of the user. Empty
	// ignores every such claim.
	GroupsClaim string
}

// maxClaimGroups bounds the groups of one token. An identity provider that knows
// more has to send the ones that matter here.
const maxClaimGroups = 200

type federatedAuth struct {
	cfg  FederatedConfig
	dir  identity.Directory
	jwks *JWKS
	// keys binds every accepted issuer to its own key set. A token is verified
	// only against the keys of the issuer it names, so a key trusted for one
	// issuer can never mint a token that resolves in another issuer's links.
	keys   map[string]*JWKS
	parser *jwt.Parser
}

// errUnknownIssuer marks a token whose iss has no bound key set.
var errUnknownIssuer = errors.New("federated: issuer has no key set")

// Health reports whether the signing key source is usable. It is nil for a
// static PEM key and an error while a remote key set refresh keeps failing.
func (a *federatedAuth) Health() error { return a.jwks.Health() }

// NewFederated validates configuration and returns the JWT authenticator.
// jwks must hold one key set per issuer, in the order of cfg.Issuer; a single
// key set shared by several issuers is refused.
func NewFederated(cfg FederatedConfig, dir identity.Directory, jwks *JWKS) (Authenticator, error) {
	if cfg.Issuer == "" {
		return nil, fmt.Errorf("federated: issuer is required")
	}
	if cfg.Audience == "" {
		cfg.Audience = "onemem"
	}
	if cfg.TenantClaim == "" {
		cfg.TenantClaim = "tenant"
	}
	if jwks == nil {
		return nil, fmt.Errorf("federated: JWKS is required")
	}
	issuers := splitIssuers(cfg.Issuer)
	if len(issuers) == 0 {
		return nil, fmt.Errorf("federated: issuer is required")
	}
	sets := jwks.keySets()
	if len(sets) != len(issuers) {
		if len(sets) == 1 {
			return nil, fmt.Errorf("federated: %d issuers would share one key set; list one JWKS source per issuer in ONEMEM_JWKS_URL, in ONEMEM_JWT_ISSUER order", len(issuers))
		}
		return nil, fmt.Errorf("federated: %d key sets for %d issuers; ONEMEM_JWKS_URL must list exactly one source per issuer, in ONEMEM_JWT_ISSUER order", len(sets), len(issuers))
	}
	keys := make(map[string]*JWKS, len(issuers))
	for i, iss := range issuers {
		keys[iss] = sets[i]
	}
	return &federatedAuth{
		cfg:  cfg,
		dir:  dir,
		jwks: jwks,
		keys: keys,
		parser: jwt.NewParser(
			jwt.WithValidMethods([]string{"RS256", "ES256"}),
			jwt.WithAudience(cfg.Audience),
			jwt.WithExpirationRequired(),
			jwt.WithLeeway(60*time.Second),
		),
	}, nil
}

// splitIssuers normalises a comma-separated issuer list.
func splitIssuers(raw string) []string {
	out := make([]string, 0, 2)
	seen := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		iss := strings.TrimSpace(part)
		if iss == "" || seen[iss] {
			continue
		}
		seen[iss] = true
		out = append(out, iss)
	}
	return out
}

// keyfunc selects the key set bound to the token's own iss claim. The claims
// are decoded but not yet trusted here; trusting them is exactly what the
// signature check that follows decides, against that issuer's keys only.
func (a *federatedAuth) keyfunc(t *jwt.Token) (any, error) {
	iss, err := t.Claims.GetIssuer()
	if err != nil {
		return nil, errUnknownIssuer
	}
	ks, ok := a.keys[iss]
	if !ok {
		return nil, errUnknownIssuer
	}
	return ks.Keyfunc(t)
}

func (a *federatedAuth) Authenticate(ctx context.Context, r *http.Request) (Principal, error) {
	raw, ok := bearerToken(r)
	if !ok {
		return Principal{}, Unauthenticated("missing bearer token")
	}
	claims := jwt.MapClaims{}
	if _, err := a.parser.ParseWithClaims(raw, claims, a.keyfunc); err != nil {
		if errors.Is(err, errUnknownIssuer) {
			return Principal{}, InvalidIssuer()
		}
		return Principal{}, mapJWTError(err)
	}

	iss, _ := claims.GetIssuer()
	if _, ok := a.keys[iss]; !ok {
		return Principal{}, InvalidIssuer()
	}

	tenantExt, _ := claims[a.cfg.TenantClaim].(string)
	if strings.TrimSpace(tenantExt) == "" {
		return Principal{}, TenantMissing()
	}
	sub, _ := claims.GetSubject()
	if strings.TrimSpace(sub) == "" {
		return Principal{}, Unauthenticated("subject claim missing")
	}

	link, err := a.dir.Links(ctx, iss, tenantExt, sub)
	if errors.Is(err, identity.ErrNotFound) {
		if !a.cfg.JIT {
			return Principal{}, TenantMissing()
		}
		if a.cfg.TenantRegex != nil && !a.cfg.TenantRegex.MatchString(tenantExt) {
			return Principal{}, JITDenied()
		}
		if _, _, err := a.jit(ctx, iss, tenantExt, sub); err != nil {
			return Principal{}, err
		}
		link, err = a.dir.Links(ctx, iss, tenantExt, sub)
	}
	if err != nil {
		return Principal{}, fmt.Errorf("resolve links: %w", err)
	}
	if link.TenantDisabled {
		return Principal{}, TenantDisabled()
	}
	if link.UserDisabled {
		return Principal{}, UserDisabled()
	}

	scopes, err := scopesOf(claims)
	if err != nil {
		return Principal{}, err
	}
	groups, err := groupsOf(claims, a.cfg.GroupsClaim)
	if err != nil {
		return Principal{}, err
	}
	tokenID := ""
	if jti, ok := claims["jti"].(string); ok {
		tokenID = jti
	}
	return Principal{
		TenantID: link.TenantID,
		UserID:   link.UserID,
		Scopes:   scopes,
		Mode:     config.ModeFederated,
		TokenID:  tokenID,
		Groups:   groups,
	}, nil
}

// groupsOf reads the groups claim: one group as a string, or a list of them. A
// name that cannot be a group ref, such as one with a space, is left out and gives
// no access; splitting it would name other groups.
func groupsOf(claims jwt.MapClaims, name string) (domain.GroupRefs, error) {
	raw, ok := claims[name]
	if name == "" || !ok || raw == nil {
		return "", nil
	}
	items, ok := raw.([]any)
	if !ok {
		items = []any{raw}
	}
	var refs []string
	for _, item := range items {
		ref, ok := item.(string)
		if !ok {
			return "", Unauthenticated("invalid groups claim")
		}
		if domain.ValidExternalRef(ref) {
			refs = append(refs, ref)
		}
	}
	if len(refs) > maxClaimGroups {
		return "", Unauthenticated("too many groups in the token")
	}
	return domain.NewGroupRefs(refs)
}

// scopesOf reads the scope claim, a space-separated string (RFC 8693) or a list.
// Only a token without the claim gets the default: an empty or unreadable claim
// must not widen what the issuer granted. memory.admin is for operators at the
// CLI, so an issuer cannot hand it out.
func scopesOf(claims jwt.MapClaims) ([]string, error) {
	raw, ok := claims["scope"]
	if !ok || raw == nil {
		return []string{"memory.read", "memory.write"}, nil
	}
	var scopes []string
	switch v := raw.(type) {
	case string:
		scopes = strings.Fields(v)
	case []any:
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, Unauthenticated("invalid scope claim")
			}
			scopes = append(scopes, strings.Fields(s)...)
		}
	default:
		return nil, Unauthenticated("invalid scope claim")
	}
	return slices.DeleteFunc(scopes, func(s string) bool { return s == "memory.admin" }), nil
}

func (a *federatedAuth) jit(ctx context.Context, issuer, tenantExt, sub string) (string, string, error) {
	tenantID, userID, err := a.dir.JIT(ctx, issuer, tenantExt, sub)
	if err == nil {
		return tenantID, userID, nil
	}
	if errors.Is(err, identity.ErrConflict) {
		if link, err2 := a.dir.Links(ctx, issuer, tenantExt, sub); err2 == nil {
			return link.TenantID, link.UserID, nil
		}
		return "", "", JITConflict()
	}
	return "", "", fmt.Errorf("jit: %w", err)
}

func bearerToken(r *http.Request) (string, bool) {
	h := r.Header.Get("Authorization")
	if h == "" {
		return "", false
	}
	parts := strings.SplitN(h, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return "", false
	}
	tok := strings.TrimSpace(parts[1])
	if tok == "" {
		return "", false
	}
	return tok, true
}

func mapJWTError(err error) error {
	switch {
	case errors.Is(err, jwt.ErrTokenExpired):
		return TokenExpired()
	case errors.Is(err, jwt.ErrTokenInvalidAudience):
		return InvalidAudience()
	case errors.Is(err, jwt.ErrTokenInvalidIssuer):
		return InvalidIssuer()
	default:
		return Unauthenticated("invalid token")
	}
}
