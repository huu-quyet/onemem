package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/cache"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

const claudeSession = "0190f3a2-1000-7c4e-9b21-000000000001"

func newTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	ts, _ := newTestServerWithCache(t, cache.NewNop())
	return ts
}

func newTestServerWithCache(t *testing.T, c cache.Cache) (*httptest.Server, cache.Cache) {
	t.Helper()
	ts, _ := newTestServerAt(t, c, 0)
	return ts, c
}

// newTestServerAt also returns the owner DSN so a test can seed rows the API
// has no writer for yet (profiles) and sets the schema version /readyz expects.
func newTestServerAt(t *testing.T, c cache.Cache, wantSchema int, opts ...func(*Server)) (*httptest.Server, string) {
	t.Helper()
	dbPath := testpg.DSN(t)
	ctx := context.Background()
	st, err := postgres.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("open postgres: %v", err)
	}
	t.Setenv("ONEMEM_AUTH_MODE", "embedded")
	cfg, err := config.Load(config.Overrides{DBURL: dbPath, ListenAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	pol := policy.Default()
	pv, err := policy.Version(pol)
	if err != nil {
		t.Fatalf("policy version: %v", err)
	}
	a, err := auth.Embedded(ctx, st, "local", "local")
	if err != nil {
		t.Fatalf("auth: %v", err)
	}
	srv := New(cfg, st, pol, pv, a, "0.0.1-test").WithCache(c).WithSchemaVersion(wantSchema)
	for _, opt := range opts {
		opt(srv)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		ts.Close()
		st.Close()
	})
	return ts, dbPath
}

type fixtureEvent struct {
	raw []byte
	seq int64
}

// claudeFixtures returns the nine events of the Claude Code session, seq order.
func claudeFixtures(t *testing.T) []fixtureEvent {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("..", "..", "..", "api", "fixtures", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	var out []fixtureEvent
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var meta struct {
			SessionID string `json:"session_id"`
			Seq       int64  `json:"seq"`
		}
		if err := json.Unmarshal(raw, &meta); err != nil {
			t.Fatal(err)
		}
		if meta.SessionID != claudeSession {
			continue
		}
		out = append(out, fixtureEvent{raw: raw, seq: meta.Seq})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].seq < out[j].seq })
	if len(out) != 9 {
		t.Fatalf("got %d claude fixtures, want 9", len(out))
	}
	return out
}

// postEventsJSON posts a batch of recorded fixtures in replay mode: the fixtures
// describe a session from an earlier day, and replay skips the 24h skew check.
func postEventsJSON(t *testing.T, ts *httptest.Server, body any) (*http.Response, map[string]any) {
	t.Helper()
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/v1/events", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-OneMem-Replay", "true")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("/v1/events: decode response: %v", err)
	}
	return resp, out
}

func postJSON(t *testing.T, ts *httptest.Server, path string, body any) (*http.Response, map[string]any) {
	t.Helper()
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(ts.URL+path, "application/json", bytes.NewReader(payload))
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

func getJSON(t *testing.T, ts *httptest.Server, path string) (*http.Response, map[string]any) {
	t.Helper()
	resp, err := http.Get(ts.URL + path)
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

func eventsBody(t *testing.T, evs []fixtureEvent) map[string]any {
	t.Helper()
	raw := make([]json.RawMessage, 0, len(evs))
	for _, e := range evs {
		raw = append(raw, e.raw)
	}
	return map[string]any{"events": raw}
}

func TestWriteRecallAndSessions(t *testing.T) {
	ts := newTestServer(t)
	evs := claudeFixtures(t)

	resp, out := postEventsJSON(t, ts, eventsBody(t, evs))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("write status %d: %v", resp.StatusCode, out)
	}
	accepted, _ := out["accepted"].([]any)
	if len(accepted) != 9 {
		t.Fatalf("accepted %v, want 9: %v", out["accepted"], out)
	}

	// Retrying the same batch is idempotent: everything is a duplicate.
	resp, out = postEventsJSON(t, ts, eventsBody(t, evs))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("retry status %d: %v", resp.StatusCode, out)
	}
	if duplicates, _ := out["duplicates"].([]any); len(duplicates) != 9 {
		t.Fatalf("duplicates %v, want 9", out["duplicates"])
	}
	if accepted, _ := out["accepted"].([]any); len(accepted) != 0 {
		t.Fatalf("retry accepted %v, want 0", out["accepted"])
	}

	resp, out = postJSON(t, ts, "/v1/recall", map[string]any{
		"query": "PostgreSQL", "include_context": true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("recall status %d: %v", resp.StatusCode, out)
	}
	items, _ := out["items"].([]any)
	if len(items) == 0 {
		t.Fatalf("recall returned no items: %v", out)
	}
	first, _ := items[0].(map[string]any)
	prov, _ := first["provenance"].(map[string]any)
	if ids, _ := prov["event_ids"].([]any); len(ids) == 0 {
		t.Fatalf("item has no provenance: %v", first)
	}
	ctxOut, _ := out["context"].(map[string]any)
	blocks, _ := ctxOut["blocks"].([]any)
	wantOrder := []string{"skills", "procedures", "profile", "summary", "history", "facts"}
	if len(blocks) != len(wantOrder) {
		t.Fatalf("blocks %v, want %v", blocks, wantOrder)
	}
	for i, b := range blocks {
		bm, _ := b.(map[string]any)
		if bm["id"] != wantOrder[i] {
			t.Fatalf("block %d = %v, want %s", i, bm["id"], wantOrder[i])
		}
	}

	resp, out = postJSON(t, ts, "/v1/recall", map[string]any{
		"query": "PostgreSQL", "tenant_id": "00000000-0000-0000-0000-000000000002",
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("tenant mismatch status %d: %v", resp.StatusCode, out)
	}

	// Session lookup by host id is what the adapter uses to recover its map.
	resp, out = getJSON(t, ts, "/v1/sessions?agent_id=claude-code&host_session_id=6f1c0d2e-5a4b-4c3d-8e9f-001122334455")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("sessions status %d: %v", resp.StatusCode, out)
	}
	if sessions, _ := out["sessions"].([]any); len(sessions) != 1 {
		t.Fatalf("sessions %v, want 1", out["sessions"])
	}
}

func TestRecallCachesColdBlocks(t *testing.T) {
	ts, c := newTestServerWithCache(t, cache.NewLRU(0))
	evs := claudeFixtures(t)
	if resp, out := postEventsJSON(t, ts, eventsBody(t, evs)); resp.StatusCode != http.StatusOK {
		t.Fatalf("write status %d: %v", resp.StatusCode, out)
	}

	body := map[string]any{"query": "PostgreSQL", "include_context": true}
	wantC3 := []string{"miss", "hit"}
	for i := 0; i < 2; i++ {
		resp, out := postJSON(t, ts, "/v1/recall", body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("recall %d status %d: %v", i, resp.StatusCode, out)
		}
		cacheOut, _ := out["cache"].(map[string]any)
		if cacheOut["c3"] != wantC3[i] {
			t.Fatalf("call %d: cache.c3 = %v, want %s", i, cacheOut["c3"], wantC3[i])
		}
		if _, ok := cacheOut["epoch_hot"]; !ok {
			t.Fatalf("call %d: cache block missing epoch_hot: %v", i, cacheOut)
		}
		if i == 1 && len(out["items"].([]any)) == 0 {
			t.Fatalf("C3 hit lost the items: %v", out)
		}
	}

	stats := c.Stats()
	t.Logf("cache stats: %+v", stats)
	if stats.Hits == 0 {
		t.Fatalf("second identical recall should hit the C2 cold render: %+v", stats)
	}
}

func TestEventsRejectForeignTenant(t *testing.T) {
	ts := newTestServer(t)
	raw := claudeFixtures(t)[0].raw
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	m["tenant_id"] = "00000000-0000-0000-0000-000000000002"
	body, _ := json.Marshal(m)
	resp, out := postEventsJSON(t, ts, map[string]any{"events": []json.RawMessage{body}})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status %d: %v", resp.StatusCode, out)
	}
}

func TestEventsFillWhatTheCredentialSays(t *testing.T) {
	ts := newTestServer(t)
	var start map[string]any
	if err := json.Unmarshal(claudeFixtures(t)[0].raw, &start); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"tenant_id", "user_id", "agent_id", "ts", "provenance"} {
		delete(start, name)
	}
	if resp, out := postEventsJSON(t, ts, map[string]any{"events": []any{start}}); resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %v", resp.StatusCode, out)
	}
	// What is not known from the credential is still required.
	delete(start, "session_id")
	if resp, out := postEventsJSON(t, ts, map[string]any{"events": []any{start}}); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("no session_id: status %d: %v", resp.StatusCode, out)
	}
}

func TestHealthReadyAndForgetRoute(t *testing.T) {
	ts := newTestServer(t)

	for _, path := range []string{"/healthz", "/readyz"} {
		resp, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s status %d", path, resp.StatusCode)
		}
	}

	// Nothing is stored yet. A 200 here would read as "forgotten" to the caller.
	resp, out := postJSON(t, ts, "/v1/forget", map[string]any{"selector": map[string]any{"session_id": claudeSession}, "dry_run": true})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("forget status %d: %v", resp.StatusCode, out)
	}
}
