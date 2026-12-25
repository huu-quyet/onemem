package httpserver

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/cache"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain/identity"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// curateRoutes are every registry transition an agent must not drive itself.
func curateRoutes(skillID, procID string) []string {
	return []string{
		"/v1/skills/" + skillID + "/promote",
		"/v1/skills/" + skillID + "/deprecate",
		"/v1/procedures/" + procID + "/promote",
		"/v1/procedures/" + procID + "/deprecate",
	}
}

// createRegistryRows proposes one skill and one procedure with memory.write,
// which is what an agent or adapter credential may do.
func createRegistryRows(t *testing.T, f registryFixture) (string, string) {
	t.Helper()
	status, out := registryDo(t, f.ts, http.MethodPost, "/v1/skills", skillBody("rotate-credential"))
	if status != http.StatusCreated {
		t.Fatalf("create skill: %d %v", status, out)
	}
	skill, _ := out["skill"].(map[string]any)
	skillID, _ := skill["id"].(string)
	status, out = registryDo(t, f.ts, http.MethodPost, "/v1/procedures", procedureBody("drain-and-restart"))
	if status != http.StatusCreated {
		t.Fatalf("create procedure: %d %v", status, out)
	}
	proc, _ := out["procedure"].(map[string]any)
	procID, _ := proc["id"].(string)
	if skillID == "" || procID == "" {
		t.Fatal("registry rows have no id")
	}
	return skillID, procID
}

// TestRegistryTransitionsRequireCurateScope closes the self-promotion path: a
// credential holding memory.read and memory.write (the federated default and
// the `token create` default) can propose registry rows but cannot promote or
// deprecate them, even with confirm:true.
func TestRegistryTransitionsRequireCurateScope(t *testing.T) {
	f := newRegistryFixture(t)
	f.auth.principal.Scopes = []string{"memory.read", "memory.write"}
	skillID, procID := createRegistryRows(t, f)

	for _, path := range curateRoutes(skillID, procID) {
		status, out := registryDo(t, f.ts, http.MethodPost, path, map[string]any{"confirm": true})
		if status != http.StatusForbidden {
			t.Fatalf("%s with memory.write only: %d %v", path, status, out)
		}
		if code := registryErrorCode(t, out); code != "insufficient_scope" {
			t.Fatalf("%s code = %q, want insufficient_scope", path, code)
		}
	}
	status, out := registryDo(t, f.ts, http.MethodGet, "/v1/skills/"+skillID, nil)
	if status != http.StatusOK {
		t.Fatalf("read skill: %d %v", status, out)
	}
	if skill, _ := out["skill"].(map[string]any); skill["status"] != "draft" {
		t.Fatalf("skill status = %v after rejected promote, want draft", skill["status"])
	}

	// The curator credential (CLI operator or an explicitly minted token)
	// still promotes.
	f.auth.principal.Scopes = []string{"memory.read", "memory.write", "memory.curate"}
	status, out = registryDo(t, f.ts, http.MethodPost, "/v1/skills/"+skillID+"/promote", map[string]any{"confirm": true})
	if status != http.StatusOK {
		t.Fatalf("promote with memory.curate: %d %v", status, out)
	}
	status, out = registryDo(t, f.ts, http.MethodPost, "/v1/skills/"+skillID+"/deprecate", map[string]any{"confirm": true})
	if status != http.StatusOK {
		t.Fatalf("deprecate with memory.curate: %d %v", status, out)
	}
}

// fixedDirectory resolves every federated link to one seeded identity.
type fixedDirectory struct {
	tenantID, userID string
	lookups          atomic.Int64
}

func (d *fixedDirectory) TenantBySlug(context.Context, string) (string, error) {
	return d.tenantID, nil
}
func (d *fixedDirectory) UserByExternalRef(context.Context, string, string) (string, error) {
	return d.userID, nil
}
func (d *fixedDirectory) Links(context.Context, string, string, string) (identity.Link, error) {
	return identity.Link{TenantID: d.tenantID, UserID: d.userID}, nil
}
func (d *fixedDirectory) JIT(context.Context, string, string, string) (string, string, error) {
	return d.tenantID, d.userID, nil
}
func (d *fixedDirectory) TokenByPrefix(context.Context, string) (identity.Token, error) {
	d.lookups.Add(1)
	return identity.Token{}, identity.ErrNotFound
}
func (d *fixedDirectory) TouchToken(context.Context, string) error { return nil }

// TestFederatedDefaultScopesCannotCurate runs the real JWT authenticator: a
// token without a scope claim (what an adapter or MCP host typically holds)
// gets memory.read/write only, so promote is refused end to end.
func TestFederatedDefaultScopesCannotCurate(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	pemPath := filepath.Join(t.TempDir(), "idp.pem")
	if err := os.WriteFile(pemPath, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	jwks, err := auth.NewJWKS(pemPath)
	if err != nil {
		t.Fatal(err)
	}
	const issuer = "https://idp.test"
	fed, err := auth.NewFederated(auth.FederatedConfig{Issuer: issuer, Audience: "onemem"},
		&fixedDirectory{tenantID: auth.SeedTenantID, userID: auth.SeedUserID}, jwks)
	if err != nil {
		t.Fatal(err)
	}

	f := newRegistryFixture(t)
	skillID, procID := createRegistryRows(t, f)

	ctx := context.Background()
	token, err := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
		"iss": issuer, "aud": "onemem", "sub": "agent-1", "tenant": "acme",
		"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(),
	}).SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/skills/x/promote", nil).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+token)
	p, err := fed.Authenticate(ctx, req)
	if err != nil {
		t.Fatalf("federated authenticate: %v", err)
	}
	if p.HasScope("memory.curate") {
		t.Fatalf("federated default scopes carry memory.curate: %v", p.Scopes)
	}

	f.auth.principal = p
	for _, path := range curateRoutes(skillID, procID) {
		status, out := registryDo(t, f.ts, http.MethodPost, path, map[string]any{"confirm": true})
		if status != http.StatusForbidden {
			t.Fatalf("%s with federated default scopes: %d %v", path, status, out)
		}
	}
}

// healthAuth is an authenticator whose credential source reports err.
type healthAuth struct {
	auth.Authenticator
	err error
}

func (h healthAuth) Health() error { return h.err }

// TestReadyzAuthFollowsConfiguredMode proves the auth check is computed from
// the configured mode instead of a constant: a federated JWKS that stops
// refreshing reports degraded, and readiness stays up because cached keys keep
// verifying while unknown kids fail closed.
func TestReadyzAuthFollowsConfiguredMode(t *testing.T) {
	cases := []struct {
		name string
		mode config.Mode
		err  error
		want string
	}{
		{"embedded", config.ModeEmbedded, nil, "ok"},
		{"hub-managed", config.ModeHubManaged, nil, "ok"},
		{"federated healthy", config.ModeFederated, nil, "ok"},
		{"federated jwks failing", config.ModeFederated, errors.New("jwks refresh: 503"), "degraded"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ts, _ := newTestServerAt(t, cache.NewNop(), 0, func(s *Server) {
				s.cfg.AuthMode = tc.mode
				s.auth = healthAuth{Authenticator: s.auth, err: tc.err}
			})
			res, body := getJSON(t, ts, "/readyz")
			if res.StatusCode != http.StatusOK {
				t.Fatalf("readyz = %d %v", res.StatusCode, body)
			}
			checks, _ := body["checks"].(map[string]any)
			if checks["auth"] != tc.want {
				t.Fatalf("auth = %v, want %s", checks["auth"], tc.want)
			}
		})
	}
}

// newLimitedServer builds a hub-managed server with a tiny pre-auth IP bucket.
func newLimitedServer(t *testing.T, cfg config.Config, a auth.Authenticator, opts ...func(*Server)) http.Handler {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := testpg.DSN(t)
	st, err := postgres.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg.DBURL, cfg.DataDir, cfg.MaxBodyBytes = dbPath, dir, 8<<20
	cfg.RateLimitEnabled = true
	cfg.RateLimitIPRPS, cfg.RateLimitIPBurst = 0.001, 3
	cfg.RateLimitUserRPS, cfg.RateLimitUserBurst = 100, 100
	pol := policy.Default()
	pv, err := policy.Version(pol)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(cfg, st, pol, pv, a, "test")
	for _, opt := range opts {
		opt(srv)
	}
	return srv.Handler()
}

func serve(h http.Handler, method, path, remote, bearer string, header map[string]string) int {
	req := httptest.NewRequest(method, path, nil)
	req.RemoteAddr = remote
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

// TestSCIMIsBehindIPLimiter keeps SCIM bearer guessing inside the same
// pre-auth bucket as /v1.
func TestSCIMIsBehindIPLimiter(t *testing.T) {
	h := newLimitedServer(t, config.Config{
		AuthMode: config.ModeFederated, ScimToken: "scim-secret", ScimTenant: "acme", ScimIssuer: "https://idp.test",
	}, fixedDirAuth{})
	for i := 0; i < 3; i++ {
		if code := serve(h, http.MethodGet, "/scim/v2/Users", "198.51.100.7:4000", "wrong", nil); code != http.StatusUnauthorized {
			t.Fatalf("attempt %d = %d, want 401 inside the burst", i, code)
		}
	}
	if code := serve(h, http.MethodGet, "/scim/v2/Users", "198.51.100.7:4000", "wrong", nil); code != http.StatusTooManyRequests {
		t.Fatalf("attempt over burst = %d, want 429", code)
	}
}

// fixedDirAuth rejects every request; the limiter tests never need a principal.
type fixedDirAuth struct{}

func (fixedDirAuth) Authenticate(context.Context, *http.Request) (auth.Principal, error) {
	return auth.Principal{}, auth.Unauthenticated("no")
}

func randomAPIKey(t *testing.T) string {
	t.Helper()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "om_" + base64.RawURLEncoding.EncodeToString(b)
}

// TestRandomKeyFloodStopsBeforeTokenLookups is the HTTP-level flood test: a
// stream of random API keys from one client is cut off by the pre-auth bucket,
// so the token table sees at most the burst.
func TestRandomKeyFloodStopsBeforeTokenLookups(t *testing.T) {
	dir := &fixedDirectory{tenantID: auth.SeedTenantID, userID: auth.SeedUserID}
	a, err := auth.NewAPIKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	h := newLimitedServer(t, config.Config{AuthMode: config.ModeHubManaged}, a)
	var limited int
	for i := 0; i < 100; i++ {
		switch code := serve(h, http.MethodPost, "/v1/recall", "203.0.113.9:5000", randomAPIKey(t), nil); code {
		case http.StatusUnauthorized:
		case http.StatusTooManyRequests:
			limited++
		default:
			t.Fatalf("random key %d = %d", i, code)
		}
	}
	if limited != 97 {
		t.Fatalf("limited = %d, want 97 after a burst of 3", limited)
	}
	if got := dir.lookups.Load(); got > 3 {
		t.Fatalf("token lookups = %d, want <= burst 3", got)
	}
}

// TestIPLimiterTrustsForwardedForOnlyFromConfiguredProxies keys clients behind
// a trusted proxy by their own address, and ignores the header from anyone else.
func TestIPLimiterTrustsForwardedForOnlyFromConfiguredProxies(t *testing.T) {
	nets, err := ParseTrustedProxies("10.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	h := newLimitedServer(t, config.Config{AuthMode: config.ModeHubManaged}, fixedDirAuth{},
		func(s *Server) { s.WithTrustedProxies(nets) })

	// Two clients behind the proxy get separate buckets.
	for i := 0; i < 3; i++ {
		serve(h, http.MethodPost, "/v1/recall", "10.1.2.3:443", "", map[string]string{"X-Forwarded-For": "192.0.2.10"})
	}
	if code := serve(h, http.MethodPost, "/v1/recall", "10.1.2.3:443", "", map[string]string{"X-Forwarded-For": "192.0.2.10"}); code != http.StatusTooManyRequests {
		t.Fatalf("client A over burst = %d, want 429", code)
	}
	if code := serve(h, http.MethodPost, "/v1/recall", "10.1.2.3:443", "", map[string]string{"X-Forwarded-For": "192.0.2.11"}); code != http.StatusUnauthorized {
		t.Fatalf("client B shared client A's bucket: %d", code)
	}

	// An untrusted peer cannot escape its bucket by rotating the header.
	for i := 0; i < 3; i++ {
		serve(h, http.MethodPost, "/v1/recall", "198.51.100.1:443", "", map[string]string{"X-Forwarded-For": "192.0.2.50"})
	}
	if code := serve(h, http.MethodPost, "/v1/recall", "198.51.100.1:443", "", map[string]string{"X-Forwarded-For": "192.0.2.51"}); code != http.StatusTooManyRequests {
		t.Fatalf("untrusted peer escaped its bucket via X-Forwarded-For: %d", code)
	}
}

func TestAddressesOfOneIPv6NetworkShareABucket(t *testing.T) {
	for ip, want := range map[string]string{
		"2001:db8:1:2::1":      "2001:db8:1:2::/64",
		"2001:db8:1:2:ffff::9": "2001:db8:1:2::/64",
		"2001:db8:1:3::1":      "2001:db8:1:3::/64",
		"fe80::1%eth0":         "fe80::/64",
		"192.0.2.1":            "192.0.2.1",
		"::ffff:192.0.2.1":     "::ffff:192.0.2.1",
		"not an address":       "not an address",
	} {
		if got := ipBucket(ip); got != want {
			t.Errorf("ipBucket(%s) = %s, want %s", ip, got, want)
		}
	}
}

func TestClientIPWalksOnlyTrustedHops(t *testing.T) {
	nets, err := ParseTrustedProxies("10.0.0.0/8, 172.16.0.5")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, remote, xff, want string
	}{
		{"no proxy trusted header ignored", "198.51.100.1:1", "192.0.2.1", "198.51.100.1"},
		{"trusted peer uses last hop", "10.0.0.1:1", "192.0.2.1", "192.0.2.1"},
		{"chain of trusted hops", "10.0.0.1:1", "192.0.2.1, 172.16.0.5, 10.9.9.9", "192.0.2.1"},
		{"spoofed left entry ignored", "10.0.0.1:1", "1.1.1.1, 192.0.2.1", "192.0.2.1"},
		{"malformed hop stops the walk", "10.0.0.1:1", "192.0.2.1, not-an-ip", "10.0.0.1"},
		{"trusted peer without header", "10.0.0.1:1", "", "10.0.0.1"},
		{"ipv6 hop", "10.0.0.1:1", "[2001:db8::1]", "2001:db8::1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.RemoteAddr = tc.remote
			if tc.xff != "" {
				r.Header.Set("X-Forwarded-For", tc.xff)
			}
			if got := clientIP(r, nets); got != tc.want {
				t.Fatalf("clientIP = %s, want %s", got, tc.want)
			}
		})
	}
	if _, err := ParseTrustedProxies("10.0.0.0/33"); err == nil {
		t.Fatal("invalid CIDR accepted")
	}
	if _, err := ParseTrustedProxies("proxy.internal"); err == nil {
		t.Fatal("hostname accepted as a trusted proxy")
	}
}
