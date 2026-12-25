package e2e

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// TestPGModes proves the three auth modes on PostgreSQL: embedded seed,
// federated JWT with JIT provisioning, and a hub-managed API key.
func TestPGModes(t *testing.T) {
	dsn := testpg.DSN(t)
	ctx := context.Background()

	t.Run("embedded", func(t *testing.T) {
		st, err := postgres.Open(ctx, dsn)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		t.Cleanup(st.Close)
		a, err := auth.Embedded(ctx, st, "local", "local")
		if err != nil {
			t.Fatalf("auth: %v", err)
		}
		cfg := config.Config{AuthMode: config.ModeEmbedded, DBURL: dsn, DataDir: t.TempDir()}
		h := newHarness(t, cfg, st, a, "")
		s := newSession(auth.SeedTenantID, auth.SeedUserID, "claude-code")
		runSessionFlow(t, h, s, "PostgreSQL")
	})

	t.Run("federated", func(t *testing.T) {
		st, err := postgres.Open(ctx, dsn)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		t.Cleanup(st.Close)

		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatalf("key: %v", err)
		}
		dir := t.TempDir()
		pemPath := filepath.Join(dir, "idp.pem")
		pub, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
		if err := os.WriteFile(pemPath, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pub}), 0o600); err != nil {
			t.Fatalf("pem: %v", err)
		}
		jwks, err := auth.NewJWKS(pemPath)
		if err != nil {
			t.Fatalf("jwks: %v", err)
		}
		issuer := "https://idp.test"
		fa, err := auth.NewFederated(auth.FederatedConfig{
			Issuer:      issuer,
			Audience:    "onemem",
			TenantClaim: "tenant",
			JIT:         true,
		}, st, jwks)
		if err != nil {
			t.Fatalf("federated: %v", err)
		}

		tenantID, userID, err := st.JIT(ctx, issuer, "acme", "user-1")
		if err != nil {
			t.Fatalf("jit: %v", err)
		}
		claims := jwt.MapClaims{
			"iss":    issuer,
			"aud":    "onemem",
			"sub":    "user-1",
			"tenant": "acme",
			"iat":    time.Now().Unix(),
			"exp":    time.Now().Add(time.Hour).Unix(),
			"scope":  "memory.read memory.write memory.forget memory.curate",
		}
		tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
		signed, err := tok.SignedString(key)
		if err != nil {
			t.Fatalf("sign: %v", err)
		}

		cfg := config.Config{AuthMode: config.ModeFederated, DBURL: dsn, DataDir: t.TempDir()}
		h := newHarness(t, cfg, st, fa, signed)
		s := newSession(tenantID, userID, "claude-code")
		runSessionFlow(t, h, s, "PostgreSQL")

		claims["exp"] = time.Now().Add(-time.Minute).Unix()
		expired, _ := jwt.NewWithClaims(jwt.SigningMethodRS256, claims).SignedString(key)
		h.token = expired
		status, _ := h.do("POST", "/v1/recall", map[string]any{"query": "x"})
		mustStatus(t, status, 401, "expired token")
	})

	t.Run("hub_managed", func(t *testing.T) {
		st, err := postgres.Open(ctx, dsn)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		t.Cleanup(st.Close)
		admin, err := postgres.OpenAdmin(ctx, dsn)
		if err != nil {
			t.Fatalf("admin: %v", err)
		}
		defer admin.Close(ctx)

		slug := "hm-" + randomSuffix()
		if _, err := admin.CreateTenant(ctx, slug, "Hub Managed"); err != nil {
			t.Fatalf("tenant: %v", err)
		}
		if _, err := admin.CreateUser(ctx, slug, "user-1", "User One"); err != nil {
			t.Fatalf("user: %v", err)
		}
		token, prefix, _, err := admin.CreateToken(ctx, slug, "user-1", "e2e", []string{"memory.read", "memory.write", "memory.forget", "memory.curate"}, 24*time.Hour)
		if err != nil {
			t.Fatalf("token: %v", err)
		}

		ka, err := auth.NewAPIKey(st)
		if err != nil {
			t.Fatalf("apikey: %v", err)
		}
		tenant, err := st.TenantBySlug(ctx, slug)
		if err != nil {
			t.Fatalf("tenant lookup: %v", err)
		}
		user, err := st.UserByExternalRef(ctx, tenant, "user-1")
		if err != nil {
			t.Fatalf("user lookup: %v", err)
		}

		cfg := config.Config{AuthMode: config.ModeHubManaged, DBURL: dsn, DataDir: t.TempDir()}
		h := newHarness(t, cfg, st, ka, token)
		s := newSession(tenant, user, "claude-code")
		runSessionFlow(t, h, s, "PostgreSQL")

		if err := admin.RevokeToken(ctx, prefix); err != nil {
			t.Fatalf("revoke: %v", err)
		}
		status, _ := h.do("POST", "/v1/recall", map[string]any{"query": "x"})
		mustStatus(t, status, 401, "revoked token")

		other, err := st.TenantBySlug(ctx, "local")
		if err != nil {
			t.Fatalf("local tenant: %v", err)
		}
		otherUser, err := st.UserByExternalRef(ctx, other, "local")
		if err != nil {
			t.Fatalf("local user: %v", err)
		}
		stolen, err := st.EventsBySession(ctx, domain.Scope{TenantID: other, UserID: otherUser}, s.id)
		if err != nil {
			t.Fatalf("cross events: %v", err)
		}
		if len(stolen) != 0 {
			t.Fatalf("cross-tenant events: %d", len(stolen))
		}
	})
}

func runSessionFlow(t *testing.T, h *harness, s session, query string) {
	t.Helper()
	status, r := h.postEvents(startEvent(s, "startup"))
	mustStatus(t, status, 200, "session_start")
	mustAccepted(t, r, 1)
	var evs []event.Event
	for i := 0; i < 5; i++ {
		evs = append(evs, turnEvent(s, event.RoleUser, "question"))
		evs = append(evs, turnEvent(s, event.RoleAssistant, "answer"))
	}
	evs = append(evs, noteEvent(s, "Recall on PostgreSQL uses pgvector for memory."))
	status, r = h.postEvents(evs...)
	mustStatus(t, status, 200, "events")
	mustAccepted(t, r, len(evs))

	status, rec := h.recall(query)
	mustStatus(t, status, 200, "recall")
	if len(rec.Items) == 0 {
		t.Fatalf("recall empty")
	}
	found := false
	for _, it := range rec.Items {
		if len(it.Provenance.EventIDs) == 0 {
			t.Fatalf("missing provenance")
		}
		if it.Content == "Recall on PostgreSQL uses pgvector for memory." {
			found = true
		}
	}
	if !found {
		t.Fatalf("note not recalled")
	}

	status, _ = h.do("POST", "/v1/compact", map[string]any{"session_id": s.id, "target_tokens": 2000})
	mustStatus(t, status, 200, "compact")
	status, _ = h.do("GET", "/readyz", nil)
	mustStatus(t, status, 200, "readyz")
}

func randomSuffix() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	const hexdigits = "0123456789abcdef"
	out := make([]byte, 8)
	for i, v := range b {
		out[i*2] = hexdigits[v>>4]
		out[i*2+1] = hexdigits[v&0xf]
	}
	return string(out)
}
