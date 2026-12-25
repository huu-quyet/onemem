package doctor

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/platform/config"
)

func TestSkewCheckLimit(t *testing.T) {
	now := time.Now()
	if c := skewCheck("clock", "database", now, now.Add(59*time.Second)); c.Status != StatusOK {
		t.Fatalf("59s skew: %+v, want ok", c)
	}
	if c := skewCheck("clock", "database", now, now.Add(-61*time.Second)); c.Status != StatusFail {
		t.Fatalf("61s skew either way: %+v, want fail", c)
	}
}

func TestPolicyFileCheck(t *testing.T) {
	if c := policyFileCheck(config.Config{}); c.Status != StatusOK {
		t.Fatalf("no file: %+v", c)
	}
	bad := filepath.Join(t.TempDir(), "onemem.json")
	if err := os.WriteFile(bad, []byte(`{"schema_version": 1, "unknown": true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if c := policyFileCheck(config.Config{PolicyFile: bad}); c.Status != StatusFail {
		t.Fatalf("invalid file: %+v, want fail", c)
	}
	if c := policyFileCheck(config.Config{PolicyFile: filepath.Join(t.TempDir(), "absent.json")}); c.Status != StatusFail {
		t.Fatalf("missing file: %+v, want fail", c)
	}
}

func TestStorageCheck(t *testing.T) {
	dir := t.TempDir()
	if c := storageCheck(config.Config{DataDir: dir}); c.Status != StatusOK {
		t.Fatalf("writable dir: %+v", c)
	}
	if c := storageCheck(config.Config{DataDir: filepath.Join(dir, "nope")}); c.Status != StatusWarn {
		t.Fatalf("absent dir: %+v, want warn", c)
	}
	file := filepath.Join(dir, "afile")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if c := storageCheck(config.Config{DataDir: file}); c.Status != StatusFail {
		t.Fatalf("file as dir: %+v, want fail", c)
	}
}

func TestJWKSReachable(t *testing.T) {
	good := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"keys":[{"kty":"RSA","kid":"k1"}]}`))
	}))
	defer good.Close()
	empty := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"keys":[]}`))
	}))
	defer empty.Close()
	down := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusBadGateway)
	}))
	defer down.Close()

	old := jwksClient
	defer func() { jwksClient = old }()
	jwksClient = good.Client()

	checks := jwksReachable(context.Background(), config.Config{JWKSURL: good.URL})
	if checks[0].Name != "jwks" || checks[0].Status != StatusOK || !strings.Contains(checks[0].Detail, "1 key") {
		t.Fatalf("good JWKS: %+v", checks)
	}
	if len(checks) != 2 || checks[1].Name != "clock-issuer" || checks[1].Status != StatusOK {
		t.Fatalf("issuer clock check missing or failing: %+v", checks)
	}

	if c := jwksReachable(context.Background(), config.Config{JWKSURL: empty.URL}); c[0].Status != StatusFail {
		t.Fatalf("empty key set: %+v, want fail", c)
	}
	if c := jwksReachable(context.Background(), config.Config{JWKSURL: down.URL}); c[0].Status != StatusFail {
		t.Fatalf("HTTP 502: %+v, want fail", c)
	}
	// One entry per issuer; an entry may be a PEM file.
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "issuer.pem")
	if err := os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	got := map[string]Status{}
	for _, c := range jwksReachable(context.Background(), config.Config{JWKSURL: good.URL + ", " + file + "," + file + ".missing"}) {
		got[c.Name] = c.Status
	}
	want := map[string]Status{"jwks-1": StatusOK, "clock-issuer-1": StatusOK, "jwks-2": StatusOK, "jwks-3": StatusFail}
	if !maps.Equal(got, want) {
		t.Fatalf("several sources: %v, want %v", got, want)
	}

	if c := jwksReachable(context.Background(), config.Config{JWKSURL: "http://insecure.example/jwks"}); c[0].Status != StatusFail {
		t.Fatalf("plain http: %+v, want fail", c)
	}
}
