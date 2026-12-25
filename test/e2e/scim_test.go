package e2e

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// TestSCIMUsers proves the SCIM surface is federated-only, tenant-bound, and
// that externalId is immutable while DELETE is a soft delete.
func TestSCIMUsers(t *testing.T) {
	dsn := testpg.DSN(t)
	ctx := context.Background()

	const (
		tenantID = "0192a000-0000-7000-8000-0000000000aa"
		userID   = "0192a000-0000-7000-8000-0000000000bb"
		slug     = "scim-co"
		issuer   = "https://idp.scim.test"
		scimTok  = "scim-test-token"
	)
	admin, err := postgres.OpenAdmin(ctx, dsn)
	if err != nil {
		t.Fatalf("admin: %v", err)
	}
	defer admin.Close(ctx)
	if err := admin.ImportTenant(ctx, tenantID, slug, "SCIM Co", userID, "owner", issuer, "scim-co-ext"); err != nil {
		t.Fatalf("import tenant: %v", err)
	}

	st, err := postgres.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(st.Close)
	a, err := auth.Embedded(ctx, st, slug, "owner")
	if err != nil {
		t.Fatalf("auth: %v", err)
	}
	cfg := config.Config{
		AuthMode:   config.ModeFederated,
		DBURL:      dsn,
		DataDir:    t.TempDir(),
		ScimToken:  scimTok,
		ScimTenant: slug,
		ScimIssuer: issuer,
	}
	h := newHarness(t, cfg, st, a, scimTok)

	created := map[string]any{}
	status, body := h.do("POST", "/scim/v2/Users", map[string]any{
		"schemas":    []string{"urn:ietf:params:scim:schemas:core:2.0:User"},
		"externalId": "ext-1",
		"userName":   "alice@example.test",
	})
	if status != 201 {
		t.Fatalf("create scim user: status %d body %s", status, body)
	}
	if err := json.Unmarshal(body, &created); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	id, _ := created["id"].(string)
	if id == "" {
		t.Fatalf("create returned no id: %s", body)
	}

	status, body = h.do("POST", "/scim/v2/Users", map[string]any{"externalId": "ext-1", "userName": "dup"})
	mustStatus(t, status, 409, "duplicate externalId")
	if !strings.Contains(string(body), "duplicate") && !strings.Contains(string(body), "unique") && !strings.Contains(string(body), "conflict") {
		t.Fatalf("duplicate response was not a conflict detail: %s", body)
	}

	status, _ = h.do("GET", "/scim/v2/Users", nil)
	mustStatus(t, status, 200, "list users")

	status, body = h.do("PUT", "/scim/v2/Users/"+id, map[string]any{
		"externalId": "ext-renamed",
		"userName":   "alice@example.test",
	})
	mustStatus(t, status, 400, "immutable externalId")
	if !strings.Contains(string(body), "immutable") {
		t.Fatalf("expected immutability message, got %s", body)
	}

	status, body = h.do("PUT", "/scim/v2/Users/"+id, map[string]any{
		"externalId": "ext-1",
		"userName":   "alice.renamed@example.test",
		"active":     false,
	})
	mustStatus(t, status, 200, "deactivate via PUT")
	if !strings.Contains(string(body), `"active":false`) {
		t.Fatalf("user still active: %s", body)
	}

	// A JIT login for the same external id must not clear disabled_at.
	if _, _, err := st.JIT(ctx, issuer, slug, "ext-1"); err != nil {
		t.Fatalf("jit: %v", err)
	}
	stored, err := st.ScimUserByID(ctx, tenantID, id)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if stored.Active || stored.DisabledAt == nil {
		t.Fatal("jit resurrected a disabled scim user")
	}

	status, _ = h.do("DELETE", "/scim/v2/Users/"+id, nil)
	mustStatus(t, status, 204, "soft delete")
	status, body = h.do("GET", "/scim/v2/Users/"+id, nil)
	mustStatus(t, status, 200, "deleted user is retained")
	if !strings.Contains(string(body), `"active":false`) {
		t.Fatalf("deleted user active: %s", body)
	}

	h.token = "wrong-token"
	status, _ = h.do("GET", "/scim/v2/Users", nil)
	mustStatus(t, status, 401, "tenant-bearer required")
}
