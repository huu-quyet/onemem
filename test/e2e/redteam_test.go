package e2e

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/cache"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// TestRedTeamIdentity covers the three identity failure modes the security
// review called out: a cached recall leaking across users, two issuers
// colliding on the same `sub`, and SCIM being usable against another tenant.
func TestRedTeamIdentity(t *testing.T) {
	dsn := testpg.DSN(t)
	ctx := context.Background()

	st, err := postgres.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(st.Close)

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemPath := filepath.Join(t.TempDir(), "idp.pem")
	pub, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err := os.WriteFile(pemPath, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pub}), 0o600); err != nil {
		t.Fatal(err)
	}
	jwks, err := auth.NewJWKS(pemPath)
	if err != nil {
		t.Fatal(err)
	}
	const issuer = "https://idp.redteam.test"
	fa, err := auth.NewFederated(auth.FederatedConfig{
		Issuer: issuer, Audience: "onemem", TenantClaim: "tenant", JIT: true,
	}, st, jwks)
	if err != nil {
		t.Fatal(err)
	}

	admin, err := postgres.OpenAdmin(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	const (
		alphaID  = "0193b000-0000-7000-8000-0000000000aa"
		alphaUID = "0193b000-0000-7000-8000-0000000000bb"
		betaID   = "0193b000-0000-7000-8000-0000000000cc"
		betaUID  = "0193b000-0000-7000-8000-0000000000dd"
	)
	if err := admin.ImportTenant(ctx, alphaID, "alpha", "Alpha", alphaUID, "owner", issuer, "alpha"); err != nil {
		t.Fatal(err)
	}
	if err := admin.ImportTenant(ctx, betaID, "beta", "Beta", betaUID, "owner", "https://idp.other.test", "beta"); err != nil {
		t.Fatal(err)
	}

	tenantA, userA, err := st.JIT(ctx, issuer, "alpha", "shared-sub")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.JIT(ctx, issuer, "alpha", "second-sub"); err != nil {
		t.Fatal(err)
	}
	if err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{AuthMode: config.ModeFederated, DBURL: dsn, DataDir: t.TempDir()}
	h := newHarnessWithCache(t, cfg, st, fa, signJWT(t, key, issuer, "alpha", "shared-sub"), cache.NewLRU(256))

	s := newSession(tenantA, userA, "claude-code")
	status, r := h.postEvents(startEvent(s, "startup"))
	mustStatus(t, status, 200, "alice session")
	mustAccepted(t, r, 1)
	status, r = h.postEvents(noteEvent(s, "alice-only-marker"))
	mustStatus(t, status, 200, "alice note")
	mustAccepted(t, r, 1)
	status, rec := h.recall("alice-only-marker")
	mustStatus(t, status, 200, "alice recall")
	if len(rec.Items) == 0 {
		t.Fatal("alice cannot recall her own note")
	}

	h.token = signJWT(t, key, issuer, "alpha", "second-sub")
	status, rec = h.recall("alice-only-marker")
	mustStatus(t, status, 200, "bob recall")
	if len(rec.Items) != 0 {
		t.Fatalf("cached recall leaked across users: %d items", len(rec.Items))
	}

	// Same sub, different issuer: the external ref is namespaced, so the two
	// identities must not share a user or a tenant link.
	otherIssuer := "https://idp.other.test"
	betaTenant, betaUser, err := st.JIT(ctx, otherIssuer, "beta", "shared-sub")
	if err != nil {
		t.Fatalf("jit other issuer: %v", err)
	}
	if betaTenant == tenantA || betaUser == userA {
		t.Fatal("sub collision reused the first identity")
	}
	link, err := st.Links(ctx, otherIssuer, "beta", "shared-sub")
	if err != nil {
		t.Fatalf("links other issuer: %v", err)
	}
	if link.TenantID != betaTenant || link.UserID != betaUser {
		t.Fatalf("other-issuer link resolved to %+v", link)
	}
	if _, err := st.Links(ctx, otherIssuer, "alpha", "second-sub"); err == nil {
		t.Fatal("issuer B resolved a link created by issuer A")
	}

	// SCIM is bound to one tenant: ids and external ids from beta are invisible.
	const scimTok = "redteam-scim-token"
	scfg := cfg
	scfg.ScimToken = scimTok
	scfg.ScimTenant = "alpha"
	scfg.ScimIssuer = issuer
	sh := newHarness(t, scfg, st, fa, scimTok)

	status, body := sh.do("POST", "/scim/v2/Users", map[string]any{"externalId": "beta-owner", "userName": "beta-owner"})
	mustStatus(t, status, 201, "scim create in alpha")
	var alphaCreated map[string]any
	if err := json.Unmarshal(body, &alphaCreated); err != nil {
		t.Fatal(err)
	}
	if alphaCreated["id"] == betaUser {
		t.Fatal("scim created the beta user id")
	}

	status, _ = sh.do("GET", "/scim/v2/Users/"+betaUser, nil)
	mustStatus(t, status, 404, "scim cannot read another tenant user")
	status, _ = sh.do("PUT", "/scim/v2/Users/"+betaUser, map[string]any{
		"externalId": "shared-sub", "userName": "hijacked",
	})
	mustStatus(t, status, 404, "scim cannot update another tenant user")

	beta, err := st.ScimUserByID(ctx, betaTenant, betaUser)
	if err != nil {
		t.Fatal(err)
	}
	if beta.UserName == "hijacked" {
		t.Fatal("scim request modified the beta user")
	}

	// And the SCIM token itself is not a general API credential.
	sh.token = scimTok
	status, _ = sh.do("POST", "/v1/recall", map[string]any{"query": "x"})
	mustStatus(t, status, 401, "scim token rejected for v1")

	_ = domain.Scope{}
}

func signJWT(t *testing.T, key *rsa.PrivateKey, issuer, tenant, sub string) string {
	t.Helper()
	claims := jwt.MapClaims{
		"iss":    issuer,
		"aud":    "onemem",
		"sub":    sub,
		"tenant": tenant,
		"iat":    time.Now().Unix(),
		"exp":    time.Now().Add(time.Hour).Unix(),
		"scope":  "memory.read memory.write memory.forget memory.curate",
	}
	signed, err := jwt.NewWithClaims(jwt.SigningMethodRS256, claims).SignedString(key)
	if err != nil {
		t.Fatalf("sign jwt: %v", err)
	}
	return signed
}

var _ = event.KindSessionStart
