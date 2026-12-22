package auth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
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

	"github.com/huu-quyet/onemem/internal/domain/identity"
)

type fakeDir struct {
	tenants       map[string]string
	users         map[string]string
	links         map[string][2]string
	disabledLinks map[string]bool
	jitCalls      int
	tokens        map[string]identity.Token
	touched       []string
}

func (f *fakeDir) TenantBySlug(_ context.Context, slug string) (string, error) {
	if id, ok := f.tenants[slug]; ok {
		return id, nil
	}
	return "", identity.ErrNotFound
}

func (f *fakeDir) UserByExternalRef(_ context.Context, tenant, ref string) (string, error) {
	if id, ok := f.users[tenant+"|"+ref]; ok {
		return id, nil
	}
	return "", identity.ErrNotFound
}

func (f *fakeDir) Links(_ context.Context, issuer, tenantExt, sub string) (identity.Link, error) {
	key := issuer + "|" + tenantExt + "|" + sub
	if v, ok := f.links[key]; ok {
		return identity.Link{TenantID: v[0], UserID: v[1], TenantDisabled: f.disabledLinks[key]}, nil
	}
	return identity.Link{}, identity.ErrNotFound
}

func (f *fakeDir) JIT(_ context.Context, issuer, tenantExt, sub string) (string, string, error) {
	f.jitCalls++
	if f.links == nil {
		f.links = map[string][2]string{}
	}
	f.links[issuer+"|"+tenantExt+"|"+sub] = [2]string{"tenant-jit", "user-jit"}
	return "tenant-jit", "user-jit", nil
}

func (f *fakeDir) TokenByPrefix(_ context.Context, prefix string) (identity.Token, error) {
	if t, ok := f.tokens[prefix]; ok {
		return t, nil
	}
	return identity.Token{}, identity.ErrNotFound
}

func (f *fakeDir) TouchToken(_ context.Context, id string) error {
	f.touched = append(f.touched, id)
	return nil
}

func testKey(t *testing.T) (*rsa.PrivateKey, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "jwks.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return key, path
}

func sign(t *testing.T, key *rsa.PrivateKey, method jwt.SigningMethod, claims jwt.MapClaims) string {
	t.Helper()
	tok := jwt.NewWithClaims(method, claims)
	s, err := tok.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func baseClaims() jwt.MapClaims {
	return jwt.MapClaims{
		"iss":    "https://issuer.test",
		"aud":    "onemem",
		"sub":    "user-1",
		"tenant": "acme",
		"exp":    time.Now().Add(time.Hour).Unix(),
		"iat":    time.Now().Unix(),
	}
}

func newFed(t *testing.T, dir identity.Directory, jit bool, pemPath string) Authenticator {
	t.Helper()
	jwks, err := NewJWKS(pemPath)
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewFederated(FederatedConfig{Issuer: "https://issuer.test", Audience: "onemem", JIT: jit}, dir, jwks)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func request(t *testing.T, token string) *http.Request {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/v1/recall", nil)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	return r
}

func codeOf(t *testing.T, err error) string {
	t.Helper()
	var ae *Error
	if !errors.As(err, &ae) {
		t.Fatalf("expected *auth.Error, got %v", err)
	}
	return ae.Code
}

func TestFederatedValidToken(t *testing.T) {
	key, path := testKey(t)
	dir := &fakeDir{links: map[string][2]string{
		"https://issuer.test|acme|user-1": {"tenant-1", "user-1"},
	}}
	a := newFed(t, dir, false, path)
	p, err := a.Authenticate(context.Background(), request(t, sign(t, key, jwt.SigningMethodRS256, baseClaims())))
	if err != nil {
		t.Fatal(err)
	}
	if p.TenantID != "tenant-1" || p.UserID != "user-1" {
		t.Fatalf("principal = %+v", p)
	}
	if !p.HasScope("memory.write") {
		t.Fatal("default scopes missing")
	}
}

func TestFederatedRejects(t *testing.T) {
	key, path := testKey(t)
	dir := &fakeDir{links: map[string][2]string{
		"https://issuer.test|acme|user-1": {"tenant-1", "user-1"},
	}}
	a := newFed(t, dir, false, path)

	t.Run("alg none", func(t *testing.T) {
		tok := jwt.NewWithClaims(jwt.SigningMethodNone, baseClaims())
		s, err := tok.SignedString(jwt.UnsafeAllowNoneSignatureType)
		if err != nil {
			t.Fatal(err)
		}
		_, err = a.Authenticate(context.Background(), request(t, s))
		if code := codeOf(t, err); code != "unauthenticated" {
			t.Fatalf("code = %s", code)
		}
	})
	t.Run("expired", func(t *testing.T) {
		c := baseClaims()
		c["exp"] = time.Now().Add(-time.Hour).Unix()
		_, err := a.Authenticate(context.Background(), request(t, sign(t, key, jwt.SigningMethodRS256, c)))
		if code := codeOf(t, err); code != "token_expired" {
			t.Fatalf("code = %s", code)
		}
	})
	t.Run("wrong audience", func(t *testing.T) {
		c := baseClaims()
		c["aud"] = "other"
		_, err := a.Authenticate(context.Background(), request(t, sign(t, key, jwt.SigningMethodRS256, c)))
		if code := codeOf(t, err); code != "invalid_audience" {
			t.Fatalf("code = %s", code)
		}
	})
	t.Run("wrong issuer", func(t *testing.T) {
		c := baseClaims()
		c["iss"] = "https://evil.test"
		_, err := a.Authenticate(context.Background(), request(t, sign(t, key, jwt.SigningMethodRS256, c)))
		if code := codeOf(t, err); code != "invalid_issuer" {
			t.Fatalf("code = %s", code)
		}
	})
	t.Run("missing tenant claim", func(t *testing.T) {
		c := baseClaims()
		delete(c, "tenant")
		_, err := a.Authenticate(context.Background(), request(t, sign(t, key, jwt.SigningMethodRS256, c)))
		if code := codeOf(t, err); code != "tenant_missing" {
			t.Fatalf("code = %s", code)
		}
	})
	t.Run("missing bearer", func(t *testing.T) {
		_, err := a.Authenticate(context.Background(), request(t, ""))
		if code := codeOf(t, err); code != "unauthenticated" {
			t.Fatalf("code = %s", code)
		}
	})
	t.Run("disabled identity", func(t *testing.T) {
		key2 := "https://issuer.test|acme|user-1"
		dir := &fakeDir{
			links:         map[string][2]string{key2: {"tenant-1", "user-1"}},
			disabledLinks: map[string]bool{key2: true},
		}
		a := newFed(t, dir, false, path)
		_, err := a.Authenticate(context.Background(), request(t, sign(t, key, jwt.SigningMethodRS256, baseClaims())))
		if code := codeOf(t, err); code != "tenant_disabled" {
			t.Fatalf("code = %s", code)
		}
	})
}

func TestFederatedJIT(t *testing.T) {
	key, path := testKey(t)
	dir := &fakeDir{}
	a := newFed(t, dir, true, path)
	p, err := a.Authenticate(context.Background(), request(t, sign(t, key, jwt.SigningMethodRS256, baseClaims())))
	if err != nil {
		t.Fatal(err)
	}
	if dir.jitCalls != 1 || p.TenantID != "tenant-jit" {
		t.Fatalf("jit calls = %d principal = %+v", dir.jitCalls, p)
	}
}

func TestAPIKey(t *testing.T) {
	raw := "om_abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG"
	sum := sha256.Sum256([]byte(raw))
	dir := &fakeDir{tokens: map[string]identity.Token{
		raw[:APIKeyPrefixLen]: {ID: "t1", TenantID: "tenant-1", UserID: "user-1", Hash: sum[:], Scopes: []string{"memory.read"}},
	}}
	a, err := NewAPIKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	p, err := a.Authenticate(context.Background(), request(t, raw))
	if err != nil {
		t.Fatal(err)
	}
	if p.TenantID != "tenant-1" || p.TokenID != "t1" {
		t.Fatalf("principal = %+v", p)
	}
	if len(dir.touched) != 1 {
		t.Fatal("last_used_at not touched")
	}
	if _, err := a.Authenticate(context.Background(), request(t, raw+"x")); err == nil {
		t.Fatal("wrong key accepted")
	}
}

func TestAPIKeyRejectedStates(t *testing.T) {
	raw := "om_abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG"
	sum := sha256.Sum256([]byte(raw))
	expired := time.Now().Add(-time.Minute)
	revoked := time.Now().Add(-time.Minute)
	cases := []struct {
		name string
		tok  identity.Token
		code string
	}{
		{"revoked", identity.Token{ID: "t", Hash: sum[:], Revoked: &revoked}, "token_revoked"},
		{"expired", identity.Token{ID: "t", Hash: sum[:], Expires: &expired}, "token_expired"},
		{"tenant disabled", identity.Token{ID: "t", Hash: sum[:], TenantDisabled: true}, "tenant_disabled"},
		{"user disabled", identity.Token{ID: "t", Hash: sum[:], UserDisabled: true}, "user_disabled"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := &fakeDir{tokens: map[string]identity.Token{raw[:APIKeyPrefixLen]: tc.tok}}
			a, _ := NewAPIKey(dir)
			_, err := a.Authenticate(context.Background(), request(t, raw))
			if code := codeOf(t, err); code != tc.code {
				t.Fatalf("code = %s", code)
			}
		})
	}
}

func TestEmbedded(t *testing.T) {
	dir := &fakeDir{
		tenants: map[string]string{"local": "tenant-1"},
		users:   map[string]string{"tenant-1|local": "user-1"},
	}
	a, err := Embedded(context.Background(), dir, "local", "local")
	if err != nil {
		t.Fatal(err)
	}
	p, err := a.Authenticate(context.Background(), request(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	if p.TenantID != "tenant-1" || p.UserID != "user-1" {
		t.Fatalf("principal = %+v", p)
	}
}

func TestJWKSRejectsPlainHTTPAndPrivateIP(t *testing.T) {
	if _, err := NewJWKS("http://issuer.test/jwks"); err == nil {
		t.Fatal("plain http accepted")
	}
	if _, err := NewJWKS("https://127.0.0.1/jwks"); err == nil {
		t.Fatal("loopback jwks accepted")
	}
}
