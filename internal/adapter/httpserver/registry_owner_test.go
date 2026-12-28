package httpserver

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/platform/config"
)

// TestSharedProcedureOverHTTP shares a procedure with the tenant and retires it
// again, while a colleague recalls through a warm cache.
func TestSharedProcedureOverHTTP(t *testing.T) {
	f := newRegistryFixture(t)
	colleague := uuid.Must(uuid.NewV7()).String()
	if _, err := f.db.Exec(`INSERT INTO users (id, tenant_id, external_ref) VALUES ($1, $2, 'colleague')`, colleague, auth.SeedTenantID); err != nil {
		t.Fatal(err)
	}
	as := func(user string, extra ...string) {
		f.auth.principal = auth.Principal{
			TenantID: auth.SeedTenantID, UserID: user, AgentID: "claude-code", Mode: config.ModeEmbedded,
			Scopes: append([]string{"memory.read", "memory.write", "memory.curate"}, extra...),
		}
	}
	body := map[string]any{
		"name": "restart-billing", "owner": "tenant", "goal": "Restart the billing worker safely.",
		"steps": []string{"drain the billing queue", "restart the billing worker"}, "status": "shadow",
	}

	// memory.curate alone is what agents hold to record decisions.
	as(auth.SeedUserID)
	if code, got := registryDo(t, f.ts, http.MethodPost, "/v1/procedures", body); code != http.StatusForbidden {
		t.Fatalf("sharing without memory.share = %d %v, want 403", code, got)
	}
	as(auth.SeedUserID, scopeShare)
	code, got := registryDo(t, f.ts, http.MethodPost, "/v1/procedures", body)
	if code != http.StatusCreated {
		t.Fatalf("share = %d %v", code, got)
	}
	proc := got["procedure"].(map[string]any)
	id := proc["id"].(string)
	if proc["owner"] != "tenant" {
		t.Errorf("owner = %v, want tenant", proc["owner"])
	}

	// The promotion gate counts measured runs, here a colleague's. One colleague is not
	// enough evidence for everybody.
	run := func(user, status string) {
		t.Helper()
		as(user)
		_, started := registryDo(t, f.ts, http.MethodPost, "/v1/procedure_runs", map[string]any{"procedure_id": id})
		run := started["run"].(map[string]any)["id"].(string)
		if code, got := registryDo(t, f.ts, http.MethodPost, "/v1/procedure_runs/"+run+"/finish", map[string]any{"status": status}); code != http.StatusOK {
			t.Fatalf("finish run = %d %v", code, got)
		}
	}
	for range 5 {
		run(colleague, "succeeded")
	}
	refused := func(when string) {
		t.Helper()
		as(auth.SeedUserID, scopeShare)
		if code, got := registryDo(t, f.ts, http.MethodPost, "/v1/procedures/"+id+"/promote", map[string]any{"confirm": true}); code != http.StatusConflict {
			t.Errorf("promoting %s = %d %v, want 409", when, code, got)
		}
	}
	refused("after the runs of one user")
	run(auth.SeedUserID, "succeeded")
	third := uuid.Must(uuid.NewV7()).String()
	if _, err := f.db.Exec(`INSERT INTO users (id, tenant_id, external_ref) VALUES ($1, $2, 'third')`, third, auth.SeedTenantID); err != nil {
		t.Fatal(err)
	}
	run(third, "failed")
	refused("when it failed for the third user")
	run(third, "succeeded")
	as(colleague)
	if code, _ := registryDo(t, f.ts, http.MethodPost, "/v1/procedures/"+id+"/promote", map[string]any{"confirm": true}); code != http.StatusForbidden {
		t.Errorf("promoting without memory.share = %d, want 403", code)
	}

	recall := func() bool {
		t.Helper()
		as(colleague)
		code, got := registryDo(t, f.ts, http.MethodPost, "/v1/recall", map[string]any{
			"query": "restart the billing worker", "include_context": true,
		})
		if code != http.StatusOK {
			t.Fatalf("recall = %d %v", code, got)
		}
		block, ok := got["context"].(map[string]any)
		if !ok {
			t.Fatalf("recall returned no context: %v", got)
		}
		rendered, _ := block["rendered"].(string)
		return strings.Contains(rendered, "drain the billing queue")
	}
	if recall() {
		t.Error("a shadow procedure reached the context")
	}
	as(auth.SeedUserID, scopeShare)
	if code, got := registryDo(t, f.ts, http.MethodPost, "/v1/procedures/"+id+"/promote", map[string]any{"confirm": true}); code != http.StatusOK {
		t.Fatalf("promote = %d %v", code, got)
	}
	if !recall() || !recall() {
		t.Error("the promoted procedure does not reach a colleague's context")
	}
	as(auth.SeedUserID, scopeShare)
	if code, got := registryDo(t, f.ts, http.MethodPost, "/v1/procedures/"+id+"/deprecate", map[string]any{}); code != http.StatusOK {
		t.Fatalf("deprecate = %d %v", code, got)
	}
	if recall() {
		t.Error("a colleague's cache still serves the retired procedure")
	}
}
