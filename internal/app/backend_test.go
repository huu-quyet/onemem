package app

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain/identity"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// The setting has to reach the authenticator, or members lose access silently.
func TestFederatedServerReadsTheGroupsClaim(t *testing.T) {
	ctx := context.Background()
	st, err := postgres.Open(ctx, testpg.DSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "key.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	authn, err := newAuthenticator(ctx, config.Config{
		AuthMode: config.ModeFederated, JWTIssuer: "https://issuer.test", JWTAudience: "onemem",
		JWKSURL: path, JITEnabled: true, JWTGroupsClaim: "org_groups",
	}, st)
	if err != nil {
		t.Fatal(err)
	}
	token, err := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
		"iss": "https://issuer.test", "aud": "onemem", "sub": "alice", "tenant": "acme",
		"exp": time.Now().Add(time.Minute).Unix(), "org_groups": []string{"/1/ORG1"},
	}).SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/v1/skills", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	if p, err := authn.Authenticate(ctx, r); err != nil || p.Groups != "/1/ORG1" {
		t.Fatalf("groups = %q, %v", p.Groups, err)
	}
}

func TestEmbeddedTokenServesTheUsersOfAnApplication(t *testing.T) {
	ctx := context.Background()
	st, err := postgres.Open(ctx, testpg.DSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	const token = "0123456789abcdef0123456789abcdef"
	cfg := config.Config{AuthMode: config.ModeEmbedded, TenantSlug: "local", EmbeddedToken: token}
	var first string
	for range 2 { // a restart finds the same service principal
		authn, err := newAuthenticator(ctx, cfg, st)
		if err != nil {
			t.Fatal(err)
		}
		for _, header := range []string{"", token, "Bearer ", "Bearer " + token + "x", "Basic " + token} {
			r := httptest.NewRequest(http.MethodGet, "/v1/skills", nil)
			r.Header.Set("Authorization", header)
			if _, err := authn.Authenticate(ctx, r); err == nil {
				t.Fatalf("Authorization %q was accepted", header)
			}
		}
		r := httptest.NewRequest(http.MethodGet, "/v1/skills", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		p, err := authn.Authenticate(ctx, r)
		if err != nil || p.TenantID != auth.SeedTenantID || !p.HasScope("memory.delegate") {
			t.Fatalf("principal = %+v, %v", p, err)
		}
		if first == "" {
			first = p.UserID
		}
		if p.UserID != first {
			t.Fatalf("service = %s, then %s", first, p.UserID)
		}
		if user, err := st.DelegatedUser(ctx, p.TenantID, p.UserID, "application-user", true); err != nil || user == p.UserID {
			t.Fatalf("user = %q, %v", user, err)
		}
	}
	// A person is never turned into the service.
	if _, err := st.EnsureService(ctx, auth.SeedTenantID, uuid.NewString(), "local"); !errors.Is(err, identity.ErrNotService) {
		t.Fatalf("service over a person = %v", err)
	}
}
