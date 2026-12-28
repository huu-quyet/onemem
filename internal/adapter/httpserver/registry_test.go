package httpserver

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/cache"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// registryFixture is a server plus the authenticator the test can repoint at
// another principal, which is how the isolation cases change identity.
type registryFixture struct {
	ts      *httptest.Server
	srv     *Server
	st      *postgres.Store
	db      *sql.DB
	dsn     string
	auth    *switchAuth
	tenantB string
	userB   string
}

func newRegistryFixture(t *testing.T) registryFixture {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := testpg.DSN(t)
	st, err := postgres.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	tenantB := uuid.Must(uuid.NewV7()).String()
	userB := uuid.Must(uuid.NewV7()).String()
	db := testpg.SQL(t, dbPath)
	if _, err := db.Exec(`INSERT INTO tenants (id, slug, name) VALUES ($1,$2,$3)`, tenantB, "otherco", "Other Co"); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO users (id, tenant_id, external_ref, display_name) VALUES ($1,$2,$3,$4)`,
		userB, tenantB, "other", "Other"); err != nil {
		t.Fatalf("seed user: %v", err)
	}

	pol := policy.Default()
	pv, err := policy.Version(pol)
	if err != nil {
		t.Fatal(err)
	}
	authenticator := &switchAuth{principal: auth.Principal{
		TenantID: auth.SeedTenantID, UserID: auth.SeedUserID, AgentID: "claude-code",
		Scopes: []string{"memory.read", "memory.write", "memory.forget", "memory.curate"}, Mode: config.ModeEmbedded,
	}}
	srv := New(config.Config{AuthMode: config.ModeEmbedded, DBURL: dbPath, DataDir: dir, MaxBodyBytes: 8 << 20},
		st, pol, pv, authenticator, "test").WithCache(cache.NewLRU(128))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return registryFixture{ts: ts, srv: srv, st: st, db: db, dsn: dbPath, auth: authenticator, tenantB: tenantB, userB: userB}
}

func (f registryFixture) asTenant(t *testing.T, tenantID, userID string) {
	t.Helper()
	f.auth.principal = auth.Principal{
		TenantID: tenantID, UserID: userID, AgentID: "claude-code",
		Scopes: []string{"memory.read", "memory.write", "memory.forget", "memory.curate"}, Mode: config.ModeEmbedded,
	}
}

func (f registryFixture) asOwner(t *testing.T) {
	t.Helper()
	f.asTenant(t, auth.SeedTenantID, auth.SeedUserID)
}

func registryDo(t *testing.T, ts *httptest.Server, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req, err := http.NewRequest(method, ts.URL+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func registryErrorCode(t *testing.T, out map[string]any) string {
	t.Helper()
	errBody, ok := out["error"].(map[string]any)
	if !ok {
		t.Fatalf("response carries no error envelope: %v", out)
	}
	code, _ := errBody["code"].(string)
	return code
}

func skillBody(name string) map[string]any {
	return map[string]any{
		"name":        name,
		"description": "rotate the billing credential",
		"when_to_use": "when the billing key leaks",
		"content":     "run scripts/rotate-key.sh and restart the worker",
		"tags":        []string{"billing"},
		"domains":     []string{"billing"},
	}
}

func procedureBody(name string) map[string]any {
	return map[string]any{
		"name":   name,
		"goal":   "drain and restart the worker",
		"steps":  []string{"open a maintenance window", "drain the queue"},
		"guards": []string{"never drain during a deploy"},
		"status": "shadow",
	}
}

func TestSkillsAreTenantScoped(t *testing.T) {
	f := newRegistryFixture(t)
	f.asOwner(t)

	status, out := registryDo(t, f.ts, http.MethodPost, "/v1/skills", skillBody("rotate-credential"))
	if status != http.StatusCreated {
		t.Fatalf("create skill: %d %v", status, out)
	}
	skill, _ := out["skill"].(map[string]any)
	id, _ := skill["id"].(string)
	if id == "" {
		t.Fatalf("created skill has no id: %v", out)
	}
	if skill["status"] != "draft" {
		t.Fatalf("status = %v, want draft", skill["status"])
	}

	// Another tenant must not see the row through list or direct read.
	f.asTenant(t, f.tenantB, f.userB)
	status, out = registryDo(t, f.ts, http.MethodGet, "/v1/skills", nil)
	if status != http.StatusOK {
		t.Fatalf("list skills: %d %v", status, out)
	}
	if items, _ := out["skills"].([]any); len(items) != 0 {
		t.Fatalf("cross-tenant list returned %d skills", len(items))
	}
	status, out = registryDo(t, f.ts, http.MethodGet, "/v1/skills/"+id, nil)
	if status != http.StatusNotFound {
		t.Fatalf("cross-tenant read: %d %v", status, out)
	}
	if code := registryErrorCode(t, out); code != "skill_not_found" {
		t.Fatalf("cross-tenant read code = %q", code)
	}
	status, out = registryDo(t, f.ts, http.MethodPost, "/v1/skills/"+id+"/promote", map[string]any{"confirm": true})
	if status != http.StatusNotFound {
		t.Fatalf("cross-tenant promote: %d %v", status, out)
	}

	// A body that names another tenant is refused even with a valid credential.
	f.asOwner(t)
	status, out = registryDo(t, f.ts, http.MethodPost, "/v1/skills", map[string]any{
		"name": "sneaky", "description": "d", "when_to_use": "w", "content": "c", "tenant_id": f.tenantB,
	})
	if status != http.StatusForbidden {
		t.Fatalf("tenant mismatch: %d %v", status, out)
	}
	if code := registryErrorCode(t, out); code != "tenant_mismatch" {
		t.Fatalf("tenant mismatch code = %q", code)
	}
}

func TestSkillPromotionNeedsConfirmation(t *testing.T) {
	f := newRegistryFixture(t)
	f.asOwner(t)

	_, out := registryDo(t, f.ts, http.MethodPost, "/v1/skills", skillBody("rotate-credential"))
	skill, _ := out["skill"].(map[string]any)
	id, _ := skill["id"].(string)

	status, out := registryDo(t, f.ts, http.MethodPost, "/v1/skills/"+id+"/promote", map[string]any{})
	if status != http.StatusBadRequest {
		t.Fatalf("promote without confirm: %d %v", status, out)
	}
	if code := registryErrorCode(t, out); code != "confirmation_required" {
		t.Fatalf("code = %q, want confirmation_required", code)
	}

	status, out = registryDo(t, f.ts, http.MethodPost, "/v1/skills/"+id+"/promote", map[string]any{"confirm": true})
	if status != http.StatusOK {
		t.Fatalf("promote: %d %v", status, out)
	}
	skill, _ = out["skill"].(map[string]any)
	if skill["status"] != "active" {
		t.Fatalf("status = %v, want active", skill["status"])
	}

	// An active status is not something a create call may ask for.
	body := skillBody("rotate-credential")
	body["status"] = "active"
	status, out = registryDo(t, f.ts, http.MethodPost, "/v1/skills", body)
	if status != http.StatusBadRequest {
		t.Fatalf("create active: %d %v", status, out)
	}
}

func TestProcedurePromotionGate(t *testing.T) {
	f := newRegistryFixture(t)
	f.asOwner(t)

	_, out := registryDo(t, f.ts, http.MethodPost, "/v1/procedures", procedureBody("drain-and-restart"))
	proc, _ := out["procedure"].(map[string]any)
	id, _ := proc["id"].(string)
	if id == "" {
		t.Fatalf("created procedure has no id: %v", out)
	}
	if proc["status"] != "shadow" {
		t.Fatalf("status = %v, want shadow", proc["status"])
	}

	// No evidence yet: the default gate is 3 runs at 0.6.
	status, out := registryDo(t, f.ts, http.MethodPost, "/v1/procedures/"+id+"/promote", map[string]any{"confirm": true})
	if status != http.StatusConflict {
		t.Fatalf("promote without runs: %d %v", status, out)
	}

	for i := 0; i < 3; i++ {
		status, out = registryDo(t, f.ts, http.MethodPost, "/v1/procedure_runs", map[string]any{"procedure_id": id})
		if status != http.StatusCreated {
			t.Fatalf("start run %d: %d %v", i, status, out)
		}
		run, _ := out["run"].(map[string]any)
		runID, _ := run["id"].(string)
		status, out = registryDo(t, f.ts, http.MethodPost, "/v1/procedure_runs/"+runID+"/finish",
			map[string]any{"status": "succeeded", "outcome": map[string]any{"ok": true}})
		if status != http.StatusOK {
			t.Fatalf("finish run %d: %d %v", i, status, out)
		}
	}

	status, out = registryDo(t, f.ts, http.MethodPost, "/v1/procedures/"+id+"/promote", map[string]any{"confirm": true})
	if status != http.StatusOK {
		t.Fatalf("promote with evidence: %d %v", status, out)
	}
	proc, _ = out["procedure"].(map[string]any)
	if proc["status"] != "active" {
		t.Fatalf("status = %v, want active", proc["status"])
	}
	if runs, _ := proc["shadow_runs"].(float64); runs != 3 {
		t.Fatalf("shadow_runs = %v, want 3", proc["shadow_runs"])
	}

	// A promotion changes what every later context injects, so it is audited.
	rows, err := f.st.AuditChain(context.Background(), auth.SeedTenantID)
	if err != nil {
		t.Fatalf("audit chain: %v", err)
	}
	audited := false
	for _, row := range rows {
		if row.Action == "procedure.promote" && row.TargetID == id {
			audited = true
		}
	}
	if !audited {
		t.Fatalf("no procedure.promote audit row for %s", id)
	}
}

func TestRecallInjectsRegistryBlocks(t *testing.T) {
	f := newRegistryFixture(t)
	f.asOwner(t)

	_, out := registryDo(t, f.ts, http.MethodPost, "/v1/skills", skillBody("rotate-credential"))
	skill, _ := out["skill"].(map[string]any)
	skillID, _ := skill["id"].(string)
	if status, out := registryDo(t, f.ts, http.MethodPost, "/v1/skills/"+skillID+"/promote", map[string]any{"confirm": true}); status != http.StatusOK {
		t.Fatalf("promote skill: %d %v", status, out)
	}

	_, out = registryDo(t, f.ts, http.MethodPost, "/v1/procedures", procedureBody("drain-and-restart"))
	proc, _ := out["procedure"].(map[string]any)
	procID, _ := proc["id"].(string)
	for i := 0; i < 3; i++ {
		_, out = registryDo(t, f.ts, http.MethodPost, "/v1/procedure_runs", map[string]any{"procedure_id": procID})
		run, _ := out["run"].(map[string]any)
		runID, _ := run["id"].(string)
		if status, out := registryDo(t, f.ts, http.MethodPost, "/v1/procedure_runs/"+runID+"/finish",
			map[string]any{"status": "succeeded"}); status != http.StatusOK {
			t.Fatalf("finish run: %d %v", status, out)
		}
	}
	if status, out := registryDo(t, f.ts, http.MethodPost, "/v1/procedures/"+procID+"/promote", map[string]any{"confirm": true}); status != http.StatusOK {
		t.Fatalf("promote procedure: %d %v", status, out)
	}

	status, out := registryDo(t, f.ts, http.MethodPost, "/v1/recall", map[string]any{
		"query":           "rotate the billing credential then drain and restart the worker",
		"budget_tokens":   4000,
		"include_context": true,
	})
	if status != http.StatusOK {
		t.Fatalf("recall: %d %v", status, out)
	}
	ctxOut, _ := out["context"].(map[string]any)
	rendered, _ := ctxOut["rendered"].(string)
	blocks, _ := ctxOut["blocks"].([]any)
	seen := map[string]bool{}
	for _, raw := range blocks {
		block, _ := raw.(map[string]any)
		id, _ := block["id"].(string)
		seen[id] = true
	}
	if !seen["skills"] {
		t.Fatalf("skills block missing: %v", blocks)
	}
	if !seen["procedures"] {
		t.Fatalf("procedures block missing: %v", blocks)
	}
	if !contains(rendered, "rotate-credential") {
		t.Fatalf("skill metadata missing from context: %q", rendered)
	}
	if contains(rendered, "scripts/rotate-key.sh") {
		t.Fatalf("skill body leaked into the context: %q", rendered)
	}
	if !contains(rendered, "never drain during a deploy") {
		t.Fatalf("procedure guards missing from context: %q", rendered)
	}
}

// TestSessionEndProjectsEpisodesInBackground checks that a session end still
// produces its episodes once the rebuild moved off the request path.
func TestSessionEndProjectsEpisodesInBackground(t *testing.T) {
	f := newRegistryFixture(t)
	f.asOwner(t)
	sessionID := uuid.Must(uuid.NewV7()).String()
	appendSession(t, f.ts, sessionID, "startup", []string{
		"rotate the billing key", "rotated and restarted the worker",
	})

	reason := "exit"
	end := event.Event{
		SchemaVersion: 1, EventID: uuid.Must(uuid.NewV7()).String(),
		TenantID: auth.SeedTenantID, UserID: auth.SeedUserID, AgentID: "claude-code",
		SessionID: sessionID, BranchID: uuid.Nil.String(), Seq: seqPtr(4),
		Ts: time.Now().UTC().Format(time.RFC3339Nano), Kind: event.KindSessionEnd,
		Session:    &event.Session{Reason: reason},
		Provenance: event.Provenance{Adapter: "claude-code/hook", AdapterVersion: "1.0.0", HostSessionID: "host-" + sessionID},
	}
	status, out := registryDo(t, f.ts, http.MethodPost, "/v1/events", map[string]any{"events": []event.Event{end}})
	if status != http.StatusOK {
		t.Fatalf("session end: %d %v", status, out)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := DrainEpisodeProjections(ctx); err != nil {
		t.Fatalf("drain episode projections: %v", err)
	}
	eps, err := f.st.ListEpisodes(ctx, domain.Scope{TenantID: auth.SeedTenantID, UserID: auth.SeedUserID},
		domain.EpisodeQuery{SessionID: sessionID})
	if err != nil {
		t.Fatalf("list episodes: %v", err)
	}
	if len(eps) != 1 || eps[0].Goal != "rotate the billing key" {
		t.Fatalf("episodes after session end = %+v, want one window for the user turn", eps)
	}
}

func contains(haystack, needle string) bool {
	return bytes.Contains([]byte(haystack), []byte(needle))
}
