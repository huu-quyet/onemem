package e2e

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// exportTenant is one tenant's user with its own API token and the identifiers
// that must never appear in another principal's export.
type exportTenant struct {
	name    string
	h       *harness
	session session
	marker  string
	ids     []string
}

// TestPGExportIsolation stores memory for two tenants, plus a second user in
// the first tenant, on one PostgreSQL database and checks that every export
// format of each principal holds its own rows and none of the others'. The
// export scope comes from the credential, so this is the cross-tenant leak
// test for GET /v1/export against the shared-schema store.
func TestPGExportIsolation(t *testing.T) {
	dsn := testpg.DSN(t)
	ctx := context.Background()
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
	ka, err := auth.NewAPIKey(st)
	if err != nil {
		t.Fatalf("apikey: %v", err)
	}
	cfg := config.Config{AuthMode: config.ModeHubManaged, DBURL: dsn, DataDir: t.TempDir()}

	suffix := randomSuffix()
	tenantA, tenantB := "exp-a-"+suffix, "exp-b-"+suffix
	for _, slug := range []string{tenantA, tenantB} {
		if _, err := admin.CreateTenant(ctx, slug, slug); err != nil {
			t.Fatalf("tenant %s: %v", slug, err)
		}
	}

	newPrincipal := func(name, slug, ref string) *exportTenant {
		t.Helper()
		if _, err := admin.CreateUser(ctx, slug, ref, ref); err != nil {
			t.Fatalf("user %s/%s: %v", slug, ref, err)
		}
		token, _, _, err := admin.CreateToken(ctx, slug, ref, "export-isolation",
			// memory.curate lets the fixture write a note, the row kind most
			// likely to be shared by mistake.
			[]string{"memory.read", "memory.write", "memory.forget", "memory.curate"}, time.Hour)
		if err != nil {
			t.Fatalf("token %s/%s: %v", slug, ref, err)
		}
		tenantID, err := st.TenantBySlug(ctx, slug)
		if err != nil {
			t.Fatalf("tenant lookup: %v", err)
		}
		userID, err := st.UserByExternalRef(ctx, tenantID, ref)
		if err != nil {
			t.Fatalf("user lookup: %v", err)
		}
		p := &exportTenant{
			name:    name,
			h:       newHarness(t, cfg, st, ka, token),
			session: newSession(tenantID, userID, "claude-code"),
			marker:  "zqexport" + name + suffix,
		}
		p.ids = []string{tenantID, userID, p.session.id, p.marker}
		return p
	}
	principals := []*exportTenant{
		newPrincipal("alpha", tenantA, "user-1"),
		newPrincipal("bravo", tenantB, "user-1"),
		// Same tenant as alpha, different user: user scope must hold too.
		newPrincipal("charlie", tenantA, "user-2"),
	}

	for _, p := range principals {
		s := p.session
		start := startEvent(s, "startup")
		turn := turnEvent(s, event.RoleUser, "remember "+p.marker+" for the release")
		note := noteEvent(s, "note "+p.marker)
		status, rc := p.h.postEvents(start, turn, note)
		mustStatus(t, status, http.StatusOK, p.name+" events")
		mustAccepted(t, rc, 3)
		p.ids = append(p.ids, start.EventID, turn.EventID, note.EventID)

		status, body := p.h.do(http.MethodPut, "/v1/profile", map[string]any{
			"agent_id": "claude-code",
			"content":  map[string]any{"marker": p.marker},
		})
		if status != http.StatusOK && status != http.StatusCreated {
			t.Fatalf("%s profile: %d %s", p.name, status, body)
		}
	}

	for _, p := range principals {
		for _, format := range []string{"json", "ndjson", "markdown"} {
			status, body := p.h.do(http.MethodGet, "/v1/export?format="+format, nil)
			mustStatus(t, status, http.StatusOK, p.name+" export "+format)
			text := string(body)
			if !strings.Contains(text, p.marker) || !strings.Contains(text, p.session.id) {
				t.Fatalf("%s %s export is missing its own rows", p.name, format)
			}
			for _, other := range principals {
				if other == p {
					continue
				}
				for _, id := range other.ids {
					if sharedTenant(p, other, id) {
						continue
					}
					if strings.Contains(text, id) {
						t.Fatalf("%s %s export leaks %s's identifier %s", p.name, format, other.name, id)
					}
				}
			}
		}
	}
}

// sharedTenant reports whether id is the tenant id two principals legitimately
// share: alpha and charlie are users of one tenant.
func sharedTenant(a, b *exportTenant, id string) bool {
	return a.session.tenant == b.session.tenant && id == a.session.tenant
}
