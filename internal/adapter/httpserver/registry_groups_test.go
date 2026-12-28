package httpserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/platform/config"
)

// TestGroupProcedureOverHTTP shares a procedure with a group. A colleague recalls
// it through a warm cache and stops getting it with the next request after leaving
// the group, whether the group came from the credential or from the database.
func TestGroupProcedureOverHTTP(t *testing.T) {
	ctx := context.Background()
	f := newRegistryFixture(t)
	const org = "/1/ORG1"
	colleague := uuid.Must(uuid.NewV7()).String()
	if _, err := f.db.Exec(`INSERT INTO users (id, tenant_id, external_ref) VALUES ($1, $2, 'colleague')`, colleague, auth.SeedTenantID); err != nil {
		t.Fatal(err)
	}
	admin, err := postgres.OpenAdmin(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	as := func(user string, groups domain.GroupRefs, extra ...string) {
		f.auth.principal = auth.Principal{
			TenantID: auth.SeedTenantID, UserID: user, AgentID: "claude-code", Mode: config.ModeEmbedded, Groups: groups,
			Scopes: append([]string{"memory.read", "memory.write", "memory.curate"}, extra...),
		}
	}
	body := map[string]any{
		"name": "restart-billing", "owner": "group", "owner_group": org, "goal": "Restart the billing worker safely.",
		"steps": []string{"drain the billing queue", "restart the billing worker"}, "status": "shadow",
	}
	create := func() (int, map[string]any) { return registryDo(t, f.ts, http.MethodPost, "/v1/procedures", body) }
	code := func(status int, got map[string]any) string {
		t.Helper()
		e, _ := got["error"].(map[string]any)
		name, _ := e["code"].(string)
		return http.StatusText(status) + " " + name
	}

	as(auth.SeedUserID, org)
	if got := code(create()); got != "Forbidden insufficient_scope" {
		t.Errorf("without memory.share = %s", got)
	}
	as(auth.SeedUserID, "", scopeShare)
	if got := code(create()); got != "Not Found group_not_found" {
		t.Errorf("outside the group = %s", got)
	}
	as(auth.SeedUserID, org, scopeShare)
	body["owner"] = "tenant"
	if got := code(create()); got != "Bad Request invalid_request" {
		t.Errorf("a group on a tenant row = %s", got)
	}
	body["owner"] = "group"
	status, got := create()
	if status != http.StatusCreated {
		t.Fatalf("share = %d %v", status, got)
	}
	proc := got["procedure"].(map[string]any)
	id := proc["id"].(string)
	if proc["owner"] != "group" || proc["owner_group"] != org {
		t.Errorf("owner = %v %v", proc["owner"], proc["owner_group"])
	}
	var audited int
	if err := f.db.QueryRow(`SELECT count(*) FROM audit_log WHERE action = 'procedure.create' AND detail->>'owner_group' = $1`, org).Scan(&audited); err != nil || audited != 1 {
		t.Errorf("%d audit rows name the group, %v", audited, err)
	}
	if _, err := f.db.Exec(`UPDATE procedures SET shadow_runs = 5, shadow_successes = 5, shadow_success_rate = 1 WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`
		WITH u AS (INSERT INTO users (id, tenant_id, external_ref) SELECT gen_random_uuid(), $1, 'member-'||n FROM generate_series(1, 3) n RETURNING id)
		INSERT INTO procedure_runs (id, tenant_id, user_id, procedure_id, status) SELECT gen_random_uuid(), $1, u.id, $2, 'succeeded' FROM u`, auth.SeedTenantID, id); err != nil {
		t.Fatal(err)
	}
	if status, got := registryDo(t, f.ts, http.MethodPost, "/v1/procedures/"+id+"/promote", map[string]any{"confirm": true}); status != http.StatusOK {
		t.Fatalf("promote = %d %v", status, got)
	}
	skillBody := map[string]any{"name": "billing", "owner": "group", "owner_group": org, "description": "d", "when_to_use": "w", "content": "c"}
	if status, got := registryDo(t, f.ts, http.MethodPost, "/v1/skills", skillBody); status != http.StatusCreated || got["skill"].(map[string]any)["owner_group"] != org {
		t.Errorf("skill = %d %v", status, got)
	}

	recall := func(groups domain.GroupRefs) bool {
		t.Helper()
		as(colleague, groups)
		status, got := registryDo(t, f.ts, http.MethodPost, "/v1/recall", map[string]any{
			"query": "restart the billing worker", "include_context": true,
		})
		if status != http.StatusOK {
			t.Fatalf("recall = %d %v", status, got)
		}
		block, _ := got["context"].(map[string]any)
		rendered, _ := block["rendered"].(string)
		return strings.Contains(rendered, "drain the billing queue")
	}
	if recall("") {
		t.Error("a procedure of a group reached somebody outside it")
	}
	if !recall(org) || !recall(org) {
		t.Error("the asserted group does not give its procedure")
	}
	if recall("") {
		t.Error("the cache serves the procedure after the credential dropped the group")
	}
	if err := admin.AddGroupMember(ctx, "local", org, "colleague"); err != nil {
		t.Fatal(err)
	}
	if !recall("") || !recall("") {
		t.Error("a stored member does not get the procedure")
	}
	if err := admin.RemoveGroupMember(ctx, "local", org, "colleague"); err != nil {
		t.Fatal(err)
	}
	if recall("") {
		t.Error("the cache serves the procedure after the member was removed")
	}
	if status, _ := registryDo(t, f.ts, http.MethodGet, "/v1/procedures/"+id, nil); status != http.StatusNotFound {
		t.Errorf("read by id after leaving = %d, want 404", status)
	}
}

// A service that acts for a user brings the groups of that user, not its own.
func TestDelegateReplacesGroups(t *testing.T) {
	f := newRegistryFixture(t)
	service := uuid.Must(uuid.NewV7()).String()
	if _, err := f.db.Exec(`INSERT INTO users (id, tenant_id, external_ref, kind) VALUES ($1, $2, 'backend', 'service')`, service, auth.SeedTenantID); err != nil {
		t.Fatal(err)
	}
	own := auth.Principal{TenantID: auth.SeedTenantID, UserID: service, Scopes: []string{scopeDelegate}, Groups: "/of/the/service"}
	s := &Server{store: f.st}
	for header, want := range map[string]domain.GroupRefs{"": "", "/2 /1 /2": "/1 /2"} {
		r := httptest.NewRequest(http.MethodGet, "/v1/skills", nil)
		r.Header.Set(userHeader, "colleague")
		if header != "" {
			r.Header.Set(groupsHeader, header)
		}
		p, err := s.delegate(r, own)
		if err != nil || p.Groups != want || p.ServiceID != service {
			t.Errorf("%q gives groups %q of %+v, %v; want %q", header, p.Groups, p, err, want)
		}
	}
}

// Every handler gets its scope from scopeOf or scopeAs. A literal would leave out
// the groups of the caller, and whatever is added to the identity next.
func TestHandlersDoNotBuildScopes(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		found := strings.Count(string(raw), "domain.Scope{")
		if name == "governance.go" {
			found-- // scopeOf
		}
		if found != 0 {
			t.Errorf("%s builds %d scopes by hand", name, found)
		}
	}
}
