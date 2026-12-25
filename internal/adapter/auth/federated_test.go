package auth

import (
	"context"
	"crypto/rsa"
	"fmt"
	"regexp"
	"testing"

	"github.com/golang-jwt/jwt/v5"

	"github.com/huu-quyet/onemem/internal/domain"
)

func newFederated(t *testing.T, cfg FederatedConfig, dir *fakeDir, pemPath string) Authenticator {
	t.Helper()
	jwks, err := NewJWKS(pemPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Audience == "" {
		cfg.Audience = "onemem"
	}
	a, err := NewFederated(cfg, dir, jwks)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// TestFederatedJITRegexDeniesUnlistedTenant keeps provisioned tenants inside
// the operator's allowlist, and proves the claim never reaches the directory.
func TestFederatedJITRegexDeniesUnlistedTenant(t *testing.T) {
	key, path := testKey(t)
	dir := &fakeDir{}
	a := newFederated(t, FederatedConfig{
		Issuer:      "https://issuer.test",
		JIT:         true,
		TenantRegex: regexp.MustCompile(`^corp-[a-z0-9-]+$`),
	}, dir, path)

	_, err := a.Authenticate(context.Background(), request(t, sign(t, key, jwt.SigningMethodRS256, baseClaims())))
	if code := codeOf(t, err); code != "jit_denied" {
		t.Fatalf("code = %s", code)
	}
	if dir.jitCalls != 0 {
		t.Fatalf("provisioned a tenant outside the allowlist: %d calls", dir.jitCalls)
	}

	claims := baseClaims()
	claims["tenant"] = "corp-acme"
	p, err := a.Authenticate(context.Background(), request(t, sign(t, key, jwt.SigningMethodRS256, claims)))
	if err != nil {
		t.Fatal(err)
	}
	if p.TenantID != "tenant-jit" {
		t.Fatalf("tenant = %s", p.TenantID)
	}
}

// TestFederatedMultiIssuer resolves links in the namespace of the token's own
// issuer, so the same sub under two issuers cannot share an identity.
func TestFederatedMultiIssuer(t *testing.T) {
	keyA, pathA := testKey(t)
	keyB, pathB := testKey(t)
	dir := &fakeDir{links: map[string][2]string{
		"https://b.test|acme|user-1": {"tenant-b", "user-b"},
	}}
	a := newFederated(t, FederatedConfig{
		Issuer: "https://a.test, https://b.test",
	}, dir, pathA+","+pathB)

	claims := baseClaims()
	claims["iss"] = "https://b.test"
	p, err := a.Authenticate(context.Background(), request(t, sign(t, keyB, jwt.SigningMethodRS256, claims)))
	if err != nil {
		t.Fatal(err)
	}
	if p.TenantID != "tenant-b" || p.UserID != "user-b" {
		t.Fatalf("principal = %+v", p)
	}

	claims["iss"] = "https://a.test"
	_, err = a.Authenticate(context.Background(), request(t, sign(t, keyA, jwt.SigningMethodRS256, claims)))
	if code := codeOf(t, err); code != "tenant_missing" {
		t.Fatalf("code = %s", code)
	}

	claims["iss"] = "https://evil.test"
	_, err = a.Authenticate(context.Background(), request(t, sign(t, keyA, jwt.SigningMethodRS256, claims)))
	if code := codeOf(t, err); code != "invalid_issuer" {
		t.Fatalf("code = %s", code)
	}
}

// TestFederatedIssuerKeysAreNotInterchangeable proves the key set is bound to
// the issuer: a key trusted for issuer A cannot mint a token that claims B and
// lands in B's link namespace, and the reverse holds too.
func TestFederatedIssuerKeysAreNotInterchangeable(t *testing.T) {
	keyA, pathA := testKey(t)
	keyB, pathB := testKey(t)
	dir := &fakeDir{links: map[string][2]string{
		"https://a.test|acme|user-1": {"tenant-a", "user-a"},
		"https://b.test|acme|user-1": {"tenant-b", "user-b"},
	}}
	a := newFederated(t, FederatedConfig{Issuer: "https://a.test,https://b.test"}, dir, pathA+","+pathB)

	for _, tc := range []struct {
		name string
		key  *rsa.PrivateKey
		iss  string
		ok   bool
	}{
		{"A signs for A", keyA, "https://a.test", true},
		{"B signs for B", keyB, "https://b.test", true},
		{"A signs for B", keyA, "https://b.test", false},
		{"B signs for A", keyB, "https://a.test", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claims := baseClaims()
			claims["iss"] = tc.iss
			p, err := a.Authenticate(context.Background(), request(t, sign(t, tc.key, jwt.SigningMethodRS256, claims)))
			if tc.ok {
				if err != nil {
					t.Fatalf("own issuer rejected: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("cross-issuer key accepted, principal = %+v", p)
			}
			if code := codeOf(t, err); code != "unauthenticated" {
				t.Fatalf("code = %s, want unauthenticated", code)
			}
		})
	}
}

// TestFederatedRefusesSharedKeySetForIssuers keeps the unsafe configuration
// from starting at all: several issuers must not share one key set, and the
// number of key sets must match the number of issuers.
func TestFederatedRefusesSharedKeySetForIssuers(t *testing.T) {
	_, pathA := testKey(t)
	_, pathB := testKey(t)
	shared, err := NewJWKS(pathA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewFederated(FederatedConfig{Issuer: "https://a.test,https://b.test"}, &fakeDir{}, shared); err == nil {
		t.Fatal("two issuers accepted one shared key set")
	}
	two, err := NewJWKS(pathA + "," + pathB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewFederated(FederatedConfig{Issuer: "https://a.test"}, &fakeDir{}, two); err == nil {
		t.Fatal("one issuer accepted two key sets")
	}
	if _, err := NewJWKS(pathA + ",," + pathB); err == nil {
		t.Fatal("empty key source accepted; it would shift the issuer binding")
	}
	if _, err := two.Keyfunc(&jwt.Token{}); err == nil {
		t.Fatal("unbound multi-source key set verified a token directly")
	}
}

// TestFederatedGroupsClaim reads the groups only from the configured claim, whole
// names only.
func TestFederatedGroupsClaim(t *testing.T) {
	key, path := testKey(t)
	many := make([]any, maxClaimGroups+1)
	for i := range many {
		many[i] = fmt.Sprintf("g%d", i)
	}
	for name, tc := range map[string]struct {
		setting string
		claim   any
		want    domain.GroupRefs
		refused bool
	}{
		"off by default":              {"", []any{"/1"}, "", false},
		"absent":                      {"groups", nil, "", false},
		"one group":                   {"groups", "/1/ORG1", "/1/ORG1", false},
		"list, sorted and unique":     {"groups", []any{"/2", "/1", "/2"}, "/1 /2", false},
		"a name with a space":         {"groups", []any{"Domain Admins", "/1"}, "/1", false},
		"a string is one name":        {"groups", "/1 /2", "", false},
		"not strings":                 {"groups", []any{"/1", 7}, "", true},
		"an object":                   {"groups", map[string]any{"/1": true}, "", true},
		"more than the server allows": {"groups", many, "", true},
	} {
		t.Run(name, func(t *testing.T) {
			a := newFederated(t, FederatedConfig{Issuer: "https://issuer.test", JIT: true, GroupsClaim: tc.setting}, &fakeDir{}, path)
			claims := baseClaims()
			if tc.claim != nil {
				claims["groups"] = tc.claim
			}
			p, err := a.Authenticate(context.Background(), request(t, sign(t, key, jwt.SigningMethodRS256, claims)))
			if tc.refused {
				if code := codeOf(t, err); code != "unauthenticated" {
					t.Fatalf("code = %s", code)
				}
				return
			}
			if err != nil || p.Groups != tc.want {
				t.Fatalf("groups = %q, %v; want %q", p.Groups, err, tc.want)
			}
		})
	}
}
