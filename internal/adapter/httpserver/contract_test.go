package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/cache"
	"github.com/huu-quyet/onemem/internal/adapter/postgres/migrate"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

func errorCode(out map[string]any) string {
	e, _ := out["error"].(map[string]any)
	code, _ := e["code"].(string)
	return code
}

func TestRecallRejectsOutOfContractRequests(t *testing.T) {
	ts := newTestServer(t)
	cases := map[string]map[string]any{
		"budget below minimum":  {"query": "x", "budget_tokens": 100},
		"budget above maximum":  {"query": "x", "budget_tokens": 30000},
		"negative budget":       {"query": "x", "budget_tokens": -1},
		"negative top_k":        {"query": "x", "top_k": -1},
		"confidence above one":  {"query": "x", "filters": map[string]any{"min_confidence": 2}},
		"valid_at not RFC 3339": {"query": "x", "filters": map[string]any{"valid_at": "yesterday"}},
		"unknown kind":          {"query": "x", "kinds": []string{"bogus"}},
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			resp, out := postJSON(t, ts, "/v1/recall", body)
			if resp.StatusCode != http.StatusBadRequest || errorCode(out) != "invalid_request" {
				t.Fatalf("status %d code %q, want 400 invalid_request (%v)", resp.StatusCode, errorCode(out), out)
			}
		})
	}

	// Malformed JSON uses the same code as every other body error.
	resp, err := http.Post(ts.URL+"/v1/recall", "application/json", strings.NewReader("{"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("malformed JSON status = %d", resp.StatusCode)
	}
}

func TestRecallValidAtSelectsFactsByValidity(t *testing.T) {
	ts := newTestServer(t)
	postEventsJSON(t, ts, eventsBody(t, claudeFixtures(t)))

	_, out := postJSON(t, ts, "/v1/recall", map[string]any{"query": "PostgreSQL"})
	// The default recall also returns journal evidence (kind "event"); the fact
	// item is the one with a validity window.
	facts := factItems(out)
	if len(facts) != 1 {
		t.Fatalf("current recall = %d fact items, want 1 (%v)", len(facts), out)
	}
	item := facts[0]
	if _, ok := item["valid_from"]; !ok {
		t.Fatal("fact item must carry valid_from")
	}
	if v, present := item["valid_to"]; !present || v != nil {
		t.Fatalf("open fact must report valid_to:null, got %v (present=%v)", v, present)
	}

	before := map[string]any{"valid_at": "2000-01-01T00:00:00Z"}
	_, out = postJSON(t, ts, "/v1/recall", map[string]any{"query": "PostgreSQL", "filters": before})
	// An as-of query is answered by the temporal fact graph only; journal hits
	// carry no validity window and are excluded.
	if n := len(out["items"].([]any)); n != 0 {
		t.Fatalf("valid_at before the fact existed returned %d items", n)
	}
	after := map[string]any{"valid_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
	_, out = postJSON(t, ts, "/v1/recall", map[string]any{"query": "PostgreSQL", "filters": after})
	if n := len(factItems(out)); n != 1 {
		t.Fatalf("valid_at after valid_from returned %d fact items, want 1", n)
	}
}

// factItems keeps the temporal-graph items and drops journal evidence.
func factItems(out map[string]any) []map[string]any {
	items, _ := out["items"].([]any)
	var facts []map[string]any
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if item["kind"] == "event" {
			continue
		}
		facts = append(facts, item)
	}
	return facts
}

func TestRecallAppliesTagFilterInsteadOfDegrading(t *testing.T) {
	ts := newTestServer(t)
	resp, out := postJSON(t, ts, "/v1/recall", map[string]any{
		"query":   "x",
		"kinds":   []string{"fact", "skill"},
		"filters": map[string]any{"tags": []string{"backend"}},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d %v", resp.StatusCode, out)
	}
	got := map[string]bool{}
	for _, d := range out["degraded"].([]any) {
		got[d.(string)] = true
	}
	if got["tags_unsupported"] {
		t.Fatalf("tags are applied now, not degraded: %v", out["degraded"])
	}
	if got["skill_unavailable"] {
		t.Fatalf("skill search is served by the registry now: %v", out["degraded"])
	}
}

func TestRecallReturnsActiveProfileInItemsAndContext(t *testing.T) {
	ts, dbPath := newTestServerAt(t, cache.NewNop(), 0)
	// Seed the row directly so the test controls every column (rendered text,
	// token count). auth.Embedded already provisioned the tenant and user.
	db := testpg.SQL(t, dbPath)
	ctx := context.Background()
	var tenant, user string
	if err := db.QueryRowContext(ctx, `SELECT tenant_id, id FROM users LIMIT 1`).Scan(&tenant, &user); err != nil {
		t.Fatalf("embedded user row: %v", err)
	}
	const rendered = "The user prefers short answers."
	if _, err := db.ExecContext(ctx, `
		INSERT INTO profiles (id, tenant_id, user_id, agent_id, version, content, rendered, token_count, source_event_ids, is_active)
		VALUES ('0190f3a2-0000-7000-8000-0000000000aa', $1, $2, '', 1, '{}', $3, 8, '{0190f3a2-0000-7000-8000-0000000000bb}', true)`,
		tenant, user, rendered); err != nil {
		t.Fatalf("seed profile: %v", err)
	}

	resp, out := postJSON(t, ts, "/v1/recall", map[string]any{
		"query": "anything", "kinds": []string{"profile"}, "include_context": true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d %v", resp.StatusCode, out)
	}
	items := out["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items = %v, want only the profile", items)
	}
	item := items[0].(map[string]any)
	if item["kind"] != "profile" || item["content"] != rendered {
		t.Fatalf("profile item = %v", item)
	}
	prov := item["provenance"].(map[string]any)["event_ids"].([]any)
	if len(prov) != 1 {
		t.Fatalf("profile provenance = %v", prov)
	}
	ctxOut := out["context"].(map[string]any)
	if !strings.Contains(ctxOut["rendered"].(string), rendered) {
		t.Fatalf("profile missing from packed context: %v", ctxOut["rendered"])
	}

	// The profile is a stable block, so the response must tell clients where the
	// cacheable prefix ends; the volatile boundary is the history block.
	hint, _ := out["cache"].(map[string]any)["hint"].(map[string]any)
	if hint == nil {
		t.Fatalf("cache.hint missing: %v", out["cache"])
	}
	if blocks, _ := hint["stable_blocks"].([]any); len(blocks) != 1 || blocks[0] != "profile" {
		t.Fatalf("stable_blocks = %v, want [profile]", hint["stable_blocks"])
	}
	if hash, _ := hint["prefix_hash"].(string); len(hash) != 16 {
		t.Fatalf("prefix_hash = %q, want 16 hex chars", hint["prefix_hash"])
	}
	if hint["volatile_from"] != "history" {
		t.Fatalf("volatile_from = %v, want history", hint["volatile_from"])
	}
	if tok, _ := hint["stable_tokens"].(float64); tok <= 0 {
		t.Fatalf("stable_tokens = %v, want > 0", hint["stable_tokens"])
	}

	// Without include_context there is no rendered text to point into.
	resp, out = postJSON(t, ts, "/v1/recall", map[string]any{"query": "anything", "kinds": []string{"profile"}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d %v", resp.StatusCode, out)
	}
	if _, ok := out["cache"].(map[string]any)["hint"]; ok {
		t.Fatalf("hint must be absent without include_context: %v", out["cache"])
	}
}

func TestCompactModeAndForgetReceipt(t *testing.T) {
	ts, _ := newTestServerWithCache(t, cache.NewNop())
	postEventsJSON(t, ts, eventsBody(t, claudeFixtures(t)))

	// api.md §5 sends mode explicitly; it must not be rejected as an unknown field.
	resp, out := postJSON(t, ts, "/v1/compact", map[string]any{
		"session_id": claudeSession, "target_tokens": 2000, "mode": "summary",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("compact with mode=summary: %d %v", resp.StatusCode, out)
	}
	// truncate is a supported request mode: it drops the oldest events and
	// records an append-only generation instead of summarizing.
	resp, out = postJSON(t, ts, "/v1/compact", map[string]any{
		"session_id": claudeSession, "target_tokens": 2000, "mode": "truncate",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("truncate: %d %v, want 200", resp.StatusCode, out)
	}
	if got, _ := out["strategy"].(string); got != "truncate" {
		t.Fatalf("truncate strategy = %q, want truncate (%v)", got, out)
	}

	resp, out = postJSON(t, ts, "/v1/forget", map[string]any{
		"selector": map[string]any{"session_id": claudeSession},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("forget: %d %v", resp.StatusCode, out)
	}
	if _, ok := out["cache_purged"].(bool); !ok {
		t.Fatalf("cache_purged must be boolean, got %T", out["cache_purged"])
	}
	if _, ok := out["purge_pending"].(bool); !ok {
		t.Fatalf("purge_pending must be boolean, got %T", out["purge_pending"])
	}
}

func TestReadyzReportsStaleSchema(t *testing.T) {
	ts, _ := newTestServerAt(t, cache.NewNop(), migrate.Latest())
	resp, out := getJSON(t, ts, "/readyz")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("matching schema: %d %v", resp.StatusCode, out)
	}

	stale, _ := newTestServerAt(t, cache.NewNop(), migrate.Latest()+1)
	resp, out = getJSON(t, stale, "/readyz")
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("stale schema: %d %v, want 503", resp.StatusCode, out)
	}
	if checks := out["checks"].(map[string]any); checks["schema"] != "stale" {
		t.Fatalf("checks = %v, want schema=stale", checks)
	}
}

// seedFact inserts a current fact for the embedded user; there is no fact
// writer on the API (facts arrive through consolidation).
func seedFact(t *testing.T, dbPath, statement string) {
	t.Helper()
	db := testpg.SQL(t, dbPath)
	var tenant, user string
	if err := db.QueryRowContext(context.Background(), `SELECT tenant_id, id FROM users LIMIT 1`).Scan(&tenant, &user); err != nil {
		t.Fatalf("embedded user row: %v", err)
	}
	if _, err := db.ExecContext(context.Background(), `
		INSERT INTO memory_facts (id, tenant_id, user_id, scope, kind, statement, confidence)
		VALUES ($1, $2, $3, 'user', 'fact', $4, 0.9)`,
		"0190f3a2-0000-7000-8000-0000000000c1", tenant, user, statement); err != nil {
		t.Fatalf("seed fact: %v", err)
	}
}

// The Claude Code adapter sends the user's raw prompt as the recall query, so a
// natural-language question must find a fact that only shares its keywords.
func TestRecallNaturalLanguagePromptFindsFact(t *testing.T) {
	ts, dbPath := newTestServerAt(t, cache.NewNop(), 0)
	seedFact(t, dbPath, "The project deploy codename is ORCHID-4417.")

	for _, prompt := range []string{
		"What is the deploy codename for the project?",
		"Please tell me the codename we use to deploy",
	} {
		resp, out := postJSON(t, ts, "/v1/recall", map[string]any{"query": prompt, "kinds": []string{"fact"}})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%q: status %d %v", prompt, resp.StatusCode, out)
		}
		items, _ := out["items"].([]any)
		if len(items) != 1 || !strings.Contains(items[0].(map[string]any)["content"].(string), "ORCHID-4417") {
			t.Fatalf("%q did not recall the fact: %v", prompt, out["items"])
		}
	}
}

// A profile belongs to one agent and is written through PUT /v1/profile. The
// recall scope is exact: another agent, or none, does not see it.
func TestRecallProfileIsScopedToItsAgent(t *testing.T) {
	ts, _ := newTestServerAt(t, cache.NewNop(), 0)

	body, _ := json.Marshal(map[string]any{
		"agent_id": "claude-code",
		"content":  map[string]any{"style": "one short sentence"},
		"rendered": "The user prefers answers in exactly one short sentence.",
	})
	req, _ := http.NewRequest(http.MethodPut, ts.URL+"/v1/profile", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	put, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	put.Body.Close()
	if put.StatusCode != http.StatusOK && put.StatusCode != http.StatusCreated {
		t.Fatalf("PUT /v1/profile status %d", put.StatusCode)
	}

	recall := func(agent string) []any {
		t.Helper()
		_, out := postJSON(t, ts, "/v1/recall", map[string]any{
			"query": "session start", "kinds": []string{"profile"},
			"scope": map[string]any{"agent_id": agent},
		})
		items, _ := out["items"].([]any)
		return items
	}
	if items := recall("claude-code"); len(items) != 1 {
		t.Fatalf("owning agent should see its profile, got %v", items)
	}
	if items := recall("other-agent"); len(items) != 0 {
		t.Fatalf("another agent must not see the profile, got %v", items)
	}
}
