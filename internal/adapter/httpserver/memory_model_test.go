package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/cache"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

func TestProfileReadUpdate(t *testing.T) {
	ts, dbPath := newTestServerAt(t, cache.NewNop(), 0)
	resp, out := getJSON(t, ts, "/v1/profile")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("empty profile status = %d %v", resp.StatusCode, out)
	}

	resp, out = putJSON(t, ts, "/v1/profile", map[string]any{
		"content": map[string]any{"role": "reviewer", "stack": []string{"go"}},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("put status = %d %v", resp.StatusCode, out)
	}
	profile := out["profile"].(map[string]any)
	if profile["version"].(float64) != 1 {
		t.Fatalf("version = %v", profile["version"])
	}
	rendered, _ := profile["rendered"].(string)
	if !strings.Contains(rendered, "role: reviewer") || !strings.Contains(rendered, "stack:") {
		t.Fatalf("rendered = %q", rendered)
	}

	resp, out = getJSON(t, ts, "/v1/profile")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get status = %d %v", resp.StatusCode, out)
	}
	if got := out["profile"].(map[string]any)["rendered"]; got != rendered {
		t.Fatalf("read back rendered = %v, want %q", got, rendered)
	}

	// A second user's active profile must never be visible to this credential.
	db := testpg.SQL(t, dbPath)
	ctx := context.Background()
	var tenant string
	if err := db.QueryRowContext(ctx, `SELECT tenant_id FROM users WHERE id = $1`, auth.SeedUserID).Scan(&tenant); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	const otherUser = "0190f3a2-7c4e-7b21-9d3a-0000000000ff"
	if _, err := db.ExecContext(ctx, `INSERT INTO users (id, tenant_id, external_ref) VALUES ($1, $2, 'other')`,
		otherUser, tenant); err != nil {
		t.Fatalf("seed other user: %v", err)
	}
	if _, err := db.ExecContext(ctx, `
		INSERT INTO profiles (id, tenant_id, user_id, agent_id, version, content, rendered, token_count, source_event_ids, is_active)
		VALUES ('0190f3a2-0000-7000-8000-0000000000cc', $1, $2, '', 1, '{}', 'other user', 2, '{}', true)`,
		tenant, otherUser); err != nil {
		t.Fatalf("seed other profile: %v", err)
	}
	_, out = getJSON(t, ts, "/v1/profile")
	if got := out["profile"].(map[string]any)["rendered"]; got == "other user" {
		t.Fatal("profile read crossed the user boundary")
	}
}

func TestDecisionConfirmationCannotBeSpoofed(t *testing.T) {
	ts, dbPath := newTestServerAt(t, cache.NewNop(), 0)
	evs := claudeFixtures(t)
	postEventsJSON(t, ts, eventsBody(t, evs))
	spoof := "0190f3a2-7c4e-7b21-9d3a-0000000000aa"
	body := curatedEvent(t, evs, "decision", map[string]any{
		"decision": map[string]any{
			"status": "accepted", "rationale": "keeps rollback simple",
			"alternatives": []string{"rolling restart"}, "scope": "storage",
		},
		"extra": map[string]any{
			"x-exp.confirmed_by": spoof,
			"x-exp.scope_key":    "prj_00000000deadbeef",
		},
	}, "blue-green deploys")
	resp, out := postEventsJSON(t, ts, map[string]any{"events": []any{body}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("decision status = %d %v", resp.StatusCode, out)
	}

	db := testpg.SQL(t, dbPath)
	var confirmed string
	if err := db.QueryRow(`SELECT confirmed_by FROM decisions`).Scan(&confirmed); err != nil {
		t.Fatalf("decision row: %v", err)
	}
	if confirmed != auth.SeedUserID {
		t.Fatalf("confirmed_by = %q, want the authenticated user %q", confirmed, auth.SeedUserID)
	}
}

func TestSemanticForgetPreviewsByDefault(t *testing.T) {
	ts, _ := newTestServerAt(t, cache.NewNop(), 0)
	evs := claudeFixtures(t)
	postEventsJSON(t, ts, eventsBody(t, evs))
	note := curatedEvent(t, evs, "note", nil, "blue-green deploy checklist")
	resp, out := postEventsJSON(t, ts, map[string]any{"events": []any{note}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("note status = %d %v", resp.StatusCode, out)
	}

	resp, out = postJSON(t, ts, "/v1/forget", map[string]any{
		"selector": map[string]any{"query": "blue-green deploy checklist"},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("forget status = %d %v", resp.StatusCode, out)
	}
	if out["dry_run"] != true {
		t.Fatalf("dry_run = %v, want default true for a query selector", out["dry_run"])
	}
	if out["facts_closed"].(float64) == 0 {
		t.Fatalf("preview closed nothing: %v", out)
	}
	if out["receipt_id"] == "" {
		t.Fatalf("preview has no receipt: %v", out)
	}

	_, out = postJSON(t, ts, "/v1/recall", map[string]any{"query": "blue-green deploy checklist"})
	if items := out["items"].([]any); len(items) == 0 {
		t.Fatal("dry run deleted the fact")
	}

	resp, out = postJSON(t, ts, "/v1/forget", map[string]any{
		"selector": map[string]any{"query": "blue-green deploy checklist"}, "dry_run": false,
	})
	if resp.StatusCode != http.StatusOK || out["dry_run"] != false {
		t.Fatalf("real forget = %d %v", resp.StatusCode, out)
	}
	_, out = postJSON(t, ts, "/v1/recall", map[string]any{"query": "blue-green deploy checklist", "kinds": []string{"fact"}})
	if items := out["items"].([]any); len(items) != 0 {
		t.Fatalf("fact survived forget: %v", items)
	}
}

func TestForgetBeforeLeavesLegalHold(t *testing.T) {
	ts, dbPath := newTestServerAt(t, cache.NewNop(), 0)
	evs := claudeFixtures(t)
	postEventsJSON(t, ts, eventsBody(t, evs))
	if resp, out := postEventsJSON(t, ts, map[string]any{"events": []any{
		curatedEvent(t, evs, "note", nil, "legal hold memo"),
	}}); resp.StatusCode != http.StatusOK {
		t.Fatalf("note status = %d %v", resp.StatusCode, out)
	}
	db := testpg.SQL(t, dbPath)
	if _, err := db.Exec(`UPDATE memory_facts SET privacy = '{"retention_class":"legal_hold"}'`); err != nil {
		t.Fatalf("mark legal hold: %v", err)
	}

	future := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	resp, out := postJSON(t, ts, "/v1/forget", map[string]any{
		"selector": map[string]any{"before": future}, "dry_run": false,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("forget before = %d %v", resp.StatusCode, out)
	}
	_, out = postJSON(t, ts, "/v1/recall", map[string]any{"query": "legal hold memo"})
	if items := out["items"].([]any); len(items) == 0 {
		t.Fatal("forget before removed a legal-hold fact")
	}
}

// curatedEvent builds a note or decision event that continues the fixture
// session at the next seq.
func curatedEvent(t *testing.T, evs []fixtureEvent, kind string, payload map[string]any, text string) map[string]any {
	t.Helper()
	last := evs[len(evs)-1]
	var parsed event.Event
	if err := json.Unmarshal(last.raw, &parsed); err != nil {
		t.Fatalf("fixture decode: %v", err)
	}
	ev := map[string]any{
		"schema_version": 1,
		"event_id":       uuid.Must(uuid.NewV7()).String(),
		"tenant_id":      parsed.TenantID,
		"user_id":        parsed.UserID,
		"agent_id":       parsed.AgentID,
		"session_id":     parsed.SessionID,
		"branch_id":      parsed.BranchID,
		"seq":            last.seq + 1,
		"ts":             time.Now().UTC().Format(time.RFC3339Nano),
		"kind":           kind,
		"content":        text,
		"provenance":     map[string]any{"adapter": "test/harness", "adapter_version": "1.0.0"},
	}
	if kind == "note" {
		ev["note"] = map[string]any{"tags": []string{"test"}}
	}
	for k, v := range payload {
		ev[k] = v
	}
	return ev
}

func putJSON(t *testing.T, ts *httptest.Server, path string, body any) (*http.Response, map[string]any) {
	t.Helper()
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPut, ts.URL+path, bytes.NewReader(payload))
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
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("%s: decode response: %v", path, err)
	}
	return resp, out
}
