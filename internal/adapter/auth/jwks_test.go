package auth

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// jwksServer serves a mutable RSA key set and counts fetches.
type jwksServer struct {
	*httptest.Server
	keys    atomic.Value // []*rsa.PrivateKey
	fetches atomic.Int32
	failing atomic.Bool
}

func newJWKSServer(t *testing.T, keys ...*rsa.PrivateKey) *jwksServer {
	t.Helper()
	s := &jwksServer{}
	s.keys.Store(keys)
	s.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.fetches.Add(1)
		if s.failing.Load() {
			http.Error(w, "upstream down", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(jwksBody(s.keys.Load().([]*rsa.PrivateKey)))
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *jwksServer) setKeys(keys ...*rsa.PrivateKey) { s.keys.Store(keys) }

func jwksBody(keys []*rsa.PrivateKey) map[string]any {
	out := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		out = append(out, map[string]any{
			"kty": "RSA",
			"kid": keyID(k),
			"alg": "RS256",
			"use": "sig",
			"n":   base64.RawURLEncoding.EncodeToString(k.N.Bytes()),
			"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(k.E)).Bytes()),
		})
	}
	return map[string]any{"keys": out}
}

func keyID(k *rsa.PrivateKey) string {
	sum := sha256.Sum256(k.N.Bytes())
	return fmt.Sprintf("key-%x", sum[:4])
}

func newRSAKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func signedToken(t *testing.T, key *rsa.PrivateKey, issuer, kid string) string {
	t.Helper()
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
		"iss":    issuer,
		"aud":    "onemem",
		"sub":    "subject-1",
		"tenant": "tenant-1",
		"exp":    time.Now().Add(time.Hour).Unix(),
	})
	tok.Header["kid"] = kid
	signed, err := tok.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	return signed
}

func parseWith(t *testing.T, j *JWKS, raw, issuer string) error {
	t.Helper()
	parser := jwt.NewParser(jwt.WithValidMethods([]string{"RS256"}), jwt.WithIssuer(issuer), jwt.WithAudience("onemem"))
	_, err := parser.Parse(raw, j.Keyfunc)
	return err
}

func TestJWKSRotatedKeyAuthenticatesWithoutRestart(t *testing.T) {
	oldKey, newKey := newRSAKey(t), newRSAKey(t)
	srv := newJWKSServer(t, oldKey)
	issuer := "https://issuer.test"
	j, err := newJWKS(srv.URL, srv.Client())
	if err != nil {
		t.Fatal(err)
	}

	if err := parseWith(t, j, signedToken(t, oldKey, issuer, keyID(oldKey)), issuer); err != nil {
		t.Fatalf("old key did not authenticate: %v", err)
	}
	if err := j.Health(); err != nil {
		t.Fatalf("health after a successful verify: %v", err)
	}

	// The provider rotates to a new key and drops the old one.
	srv.setKeys(newKey)
	if err := parseWith(t, j, signedToken(t, newKey, issuer, keyID(newKey)), issuer); err != nil {
		t.Fatalf("rotated key did not authenticate without restart: %v", err)
	}
}

func TestJWKSUnknownKIDRefreshIsRateLimited(t *testing.T) {
	key := newRSAKey(t)
	srv := newJWKSServer(t, key)
	issuer := "https://issuer.test"
	j, err := newJWKS(srv.URL, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if err := parseWith(t, j, signedToken(t, key, issuer, keyID(key)), issuer); err != nil {
		t.Fatal(err)
	}
	before := srv.fetches.Load()

	for i := 0; i < 3; i++ {
		raw := signedToken(t, key, issuer, fmt.Sprintf("unknown-%d", i))
		if err := parseWith(t, j, raw, issuer); err == nil {
			t.Fatalf("unknown kid %d verified", i)
		}
	}
	if fetched := srv.fetches.Load() - before; fetched > 2 {
		t.Fatalf("unknown kids triggered %d fetches, want at most 2", fetched)
	}
}

func TestJWKSFailsClosedWhenRefreshFails(t *testing.T) {
	key := newRSAKey(t)
	srv := newJWKSServer(t, key)
	issuer := "https://issuer.test"
	j, err := newJWKS(srv.URL, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if err := parseWith(t, j, signedToken(t, key, issuer, keyID(key)), issuer); err != nil {
		t.Fatal(err)
	}

	srv.failing.Store(true)
	raw := signedToken(t, key, issuer, "gone")
	if err := parseWith(t, j, raw, issuer); err == nil {
		t.Fatal("unknown kid verified while the key source was down")
	}
	if err := j.Health(); err == nil {
		t.Fatal("health is nil after a failed refresh")
	}
}
