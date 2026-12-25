package httpserver

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/huu-quyet/onemem/internal/adapter/cache"
)

func postWithKey(t *testing.T, ts *httptest.Server, path, key, rawBody string) (*http.Response, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, ts.URL+path, bytes.NewBufferString(rawBody))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("%s: decode: %v", path, err)
	}
	return resp, out
}

func TestCompactIdempotencyKey(t *testing.T) {
	ts, _ := newTestServerWithCache(t, cache.NewNop())
	postEventsJSON(t, ts, eventsBody(t, claudeFixtures(t)))
	body := `{"session_id":"` + claudeSession + `","target_tokens":2000}`

	resp, first := postWithKey(t, ts, "/v1/compact", "k-compact-1", body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("first: %d %v", resp.StatusCode, first)
	}
	if resp.Header.Get("Idempotency-Replayed") != "" {
		t.Fatal("the first request is not a replay")
	}

	// Same key, same JSON value in another key order and spacing: replay, not re-run.
	reordered := `{ "target_tokens": 2000,   "session_id": "` + claudeSession + `" }`
	resp, replay := postWithKey(t, ts, "/v1/compact", "k-compact-1", reordered)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("replay: %d replayed=%q %v", resp.StatusCode, resp.Header.Get("Idempotency-Replayed"), replay)
	}
	if replay["generation"] != first["generation"] {
		t.Fatalf("replay generation %v, want the original %v", replay["generation"], first["generation"])
	}

	// Same key, different payload.
	resp, out := postWithKey(t, ts, "/v1/compact", "k-compact-1",
		`{"session_id":"`+claudeSession+`","target_tokens":900}`)
	if resp.StatusCode != http.StatusConflict || errorCode(out) != "idempotency_conflict" {
		t.Fatalf("different payload: %d %v, want 409 idempotency_conflict", resp.StatusCode, out)
	}

	// Without a key the endpoint still runs every time, so the replay above
	// really skipped work instead of compact being a no-op.
	resp, fresh := postWithKey(t, ts, "/v1/compact", "", body)
	if resp.StatusCode != http.StatusOK || fresh["generation"] == first["generation"] {
		t.Fatalf("unkeyed compact: %d generation %v vs %v", resp.StatusCode, fresh["generation"], first["generation"])
	}

	// The same key on another endpoint is a different operation.
	resp, out = postWithKey(t, ts, "/v1/forget", "k-compact-1",
		`{"selector":{"session_id":"`+claudeSession+`"},"dry_run":true}`)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Idempotency-Replayed") != "" {
		t.Fatalf("forget with a compact key: %d %v", resp.StatusCode, out)
	}
}

func TestForgetIdempotencyKeyReplaysReceipt(t *testing.T) {
	ts, _ := newTestServerWithCache(t, cache.NewNop())
	postEventsJSON(t, ts, eventsBody(t, claudeFixtures(t)))
	body := `{"selector":{"session_id":"` + claudeSession + `"}}`

	_, first := postWithKey(t, ts, "/v1/forget", "k-forget-1", body)
	resp, replay := postWithKey(t, ts, "/v1/forget", "k-forget-1", body)
	if resp.Header.Get("Idempotency-Replayed") != "true" || replay["receipt_id"] != first["receipt_id"] {
		t.Fatalf("replay must return the original receipt: %v vs %v", replay["receipt_id"], first["receipt_id"])
	}
	_, other := postWithKey(t, ts, "/v1/forget", "k-forget-2", body)
	if other["receipt_id"] == first["receipt_id"] {
		t.Fatal("a new key is a new operation with its own receipt")
	}
}

func TestIdempotencyDoesNotStoreFailures(t *testing.T) {
	ts, _ := newTestServerWithCache(t, cache.NewNop())
	postEventsJSON(t, ts, eventsBody(t, claudeFixtures(t)))

	resp, out := postWithKey(t, ts, "/v1/compact", "k-retry", `{"session_id":"00000000-0000-0000-0000-00000000dead","target_tokens":2000}`)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown session: %d %v, want 404", resp.StatusCode, out)
	}
	// The failure was not stored, so a corrected retry under the same key runs.
	resp, out = postWithKey(t, ts, "/v1/compact", "k-retry", `{"session_id":"`+claudeSession+`","target_tokens":2000}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("corrected retry: %d %v, want 200", resp.StatusCode, out)
	}
}

func TestIdempotencyKeyLengthLimit(t *testing.T) {
	ts, _ := newTestServerWithCache(t, cache.NewNop())
	resp, out := postWithKey(t, ts, "/v1/compact", strings.Repeat("k", 256), `{"session_id":"x"}`)
	if resp.StatusCode != http.StatusBadRequest || errorCode(out) != "invalid_request" {
		t.Fatalf("oversized key: %d %v", resp.StatusCode, out)
	}
}

func TestOversizedBodyIsTooLargeWithAndWithoutAKey(t *testing.T) {
	ts, _ := newTestServerWithCache(t, cache.NewNop())
	body := `{"session_id":"` + strings.Repeat("x", 8<<20) + `"}`
	for _, key := range []string{"", "k-large"} {
		resp, out := postWithKey(t, ts, "/v1/compact", key, body)
		if resp.StatusCode != http.StatusRequestEntityTooLarge || errorCode(out) != "payload_too_large" {
			t.Errorf("key %q: %d %v, want 413", key, resp.StatusCode, out)
		}
	}
}
