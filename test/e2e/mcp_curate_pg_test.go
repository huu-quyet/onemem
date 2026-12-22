package e2e

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// TestPGMCPCannotCurate repeats the MCP curation boundary with a real
// hub-managed API token on PostgreSQL: the token `onemem identity token` mints
// for an MCP host without --scopes memory.curate cannot write a note or a
// decision, and MCP exposes no promote verb at all.
func TestPGMCPCannotCurate(t *testing.T) {
	dsn := testpg.DSN(t)
	ctx := context.Background()
	st, err := postgres.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	admin, err := postgres.OpenAdmin(ctx, dsn)
	if err != nil {
		t.Fatalf("admin: %v", err)
	}
	defer admin.Close(ctx)

	slug := "mcp-" + randomSuffix()
	if _, err := admin.CreateTenant(ctx, slug, slug); err != nil {
		t.Fatalf("tenant: %v", err)
	}
	if _, err := admin.CreateUser(ctx, slug, "user-1", "User One"); err != nil {
		t.Fatalf("user: %v", err)
	}
	token, _, _, err := admin.CreateToken(ctx, slug, "user-1", "mcp-host",
		[]string{"memory.read", "memory.write", "memory.forget"}, time.Hour)
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	tenantID, err := st.TenantBySlug(ctx, slug)
	if err != nil {
		t.Fatalf("tenant lookup: %v", err)
	}
	userID, err := st.UserByExternalRef(ctx, tenantID, "user-1")
	if err != nil {
		t.Fatalf("user lookup: %v", err)
	}
	ka, err := auth.NewAPIKey(st)
	if err != nil {
		t.Fatalf("apikey: %v", err)
	}
	cfg := config.Config{AuthMode: config.ModeHubManaged, DBURL: dsn, DataDir: t.TempDir()}
	h := newHarness(t, cfg, st, ka, token)

	p := auth.Principal{TenantID: tenantID, UserID: userID}
	cs := connectMCP(t, h.srv.URL, token, p)
	assertNoCurationTools(t, cs)
	for tool, args := range map[string]map[string]any{
		"note":     {"content": "deploys go through CI"},
		"decision": {"statement": "use PostgreSQL 16"},
	} {
		text, isErr, err := callTool(t, cs, tool, args)
		if err != nil || !isErr || !strings.Contains(text, "insufficient_scope") {
			t.Fatalf("%s without memory.curate: err=%v isErr=%v text=%q", tool, err, isErr, text)
		}
	}
	kinds := storedKinds(t, st, p)
	if contains(kinds, string(event.KindNote)) || contains(kinds, string(event.KindDecision)) {
		t.Fatalf("the hub stored curated memory without the scope: %v", kinds)
	}
}
