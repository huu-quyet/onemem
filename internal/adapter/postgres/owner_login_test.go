package postgres

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/postgres/migrate"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/testkit/storetest"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

func ownedDatabase(t *testing.T) string {
	t.Helper()
	dsn := testpg.OwnerDSN(t)
	if _, err := migrate.RunPostgres(context.Background(), dsn); err != nil {
		t.Fatalf("migrate as an owner without superuser rights: %v", err)
	}
	return dsn
}

// A managed PostgreSQL service gives no superuser. FORCE applies the policies to
// the owner, so everything that runs as the owner has to pass them.
func TestStoreContractOwnedByOrdinaryLogin(t *testing.T) {
	migrated := ownedDatabase(t)
	storetest.Run(t, func(t *testing.T) storetest.Store { return openTestStore(t, testpg.Clone(t, migrated)) })
}

func TestAdministrationAsOrdinaryOwner(t *testing.T) {
	ctx := context.Background()
	dsn := ownedDatabase(t)
	admin, err := OpenAdmin(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	must := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	tenantID, err := admin.CreateTenant(ctx, "acme", "Acme")
	must("create tenant", err)
	userID, err := admin.CreateUser(ctx, "acme", "an", "An")
	must("create user", err)
	_, prefix, _, err := admin.CreateToken(ctx, "acme", "an", "cli", []string{"memory.read"}, 0)
	must("create token", err)
	must("rename tenant", admin.RenameTenant(ctx, "acme", "acme-2"))
	must("import tenant", admin.ImportTenant(ctx, event.NewUUIDv7(), "beta", "Beta", event.NewUUIDv7(), "binh", "https://issuer.test", "beta-external"))
	if _, err := admin.SetIndexMeta(ctx, "other-model", 768, true); err != nil {
		t.Fatalf("change the embedding width: %v", err)
	}
	status, err := admin.EmbeddingStatus(ctx)
	must("embedding status", err)
	if status.Meta.Dim != 768 {
		t.Fatalf("dim = %d, want 768", status.Meta.Dim)
	}

	st := openTestStore(t, dsn)
	tok, err := st.TokenByPrefix(ctx, prefix)
	must("resolve token", err)
	if tok.TenantID != tenantID || tok.UserID != userID {
		t.Fatalf("token resolved to %s/%s", tok.TenantID, tok.UserID)
	}
	if _, _, err := st.JIT(ctx, "https://issuer.test", "beta-external", "new-subject"); err != nil {
		t.Fatalf("provision on first login: %v", err)
	}

	scope := domain.Scope{TenantID: tenantID, UserID: userID, AgentID: "agent"}
	session := event.NewUUIDv7()
	start := newEvent(session, event.KindSessionStart, "")
	note := withRetention(newEvent(session, event.KindNote, "The staging port is 8443."), "short")
	for _, ev := range []*event.Event{&start, &note} {
		ev.TenantID, ev.UserID = tenantID, userID
	}
	if _, err := st.AppendEvents(ctx, scope, []event.Event{start, note}, false); err != nil {
		t.Fatalf("append: %v", err)
	}
	if _, err := st.EnqueueJob(ctx, scope, domain.JobInput{Kind: "extract", Trigger: "manual", SessionID: session}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	claims, err := st.ClaimJobs(ctx, "worker", "extract", 1, time.Minute)
	must("claim", err)
	if len(claims) != 1 {
		t.Fatalf("claimed %d jobs, want 1", len(claims))
	}
	if ok, err := st.TakeBudget(ctx, scope, "llm", time.Now(), 10, 100); err != nil || !ok {
		t.Fatalf("take budget = %v, %v", ok, err)
	}
	due, err := st.DueForPurge(ctx, 0, 10)
	must("due for purge", err)
	if len(due) != 1 || due[0] != tenantID {
		t.Fatalf("due for purge = %v, want the tenant", due)
	}
	purged, err := st.PurgeShortRetention(ctx, tenantID, 10, 0)
	must("purge", err)
	if purged.Events != 1 || purged.Facts != 1 {
		t.Fatalf("purged %+v, want the note and its fact", purged)
	}
}

// A login that owns the schema can switch back to the owner, whose policy shows
// every tenant.
func TestServingRoleRefusesOrdinaryOwner(t *testing.T) {
	err := CheckServingRole(context.Background(), openTestStore(t, ownedDatabase(t)))
	if err == nil || !strings.Contains(err.Error(), "owner dsn") {
		t.Fatalf("err = %v, want the owner refused", err)
	}
}
