package app

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/huu-quyet/onemem/internal/adapter/postgres"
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
