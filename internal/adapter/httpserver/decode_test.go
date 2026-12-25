package httpserver

import (
	"net/http"
	"strings"
	"testing"

	"github.com/huu-quyet/onemem/internal/adapter/cache"
)

func TestBodyErrorsNameTheProblem(t *testing.T) {
	ts, _ := newTestServerWithCache(t, cache.NewNop())
	for _, tc := range []struct {
		path string
		body map[string]any
		want string
	}{
		{"/v1/recall", map[string]any{"query": "x", "agent_id": "a"}, `unknown field "agent_id"`},
		{"/v1/recall", map[string]any{"query": 7}, `field "query" cannot hold a JSON number`},
		{"/v1/forget", map[string]any{"session": "x"}, `unknown field "session"`},
	} {
		resp, out := postJSON(t, ts, tc.path, tc.body)
		problem, _ := out["error"].(map[string]any)
		message, _ := problem["message"].(string)
		if resp.StatusCode != http.StatusBadRequest || message != tc.want {
			t.Errorf("%s %v: %d %q, want %q", tc.path, tc.body, resp.StatusCode, message, tc.want)
		}
	}
}

// A store error names constraints and columns; the caller gets the code only.
func TestStoreErrorsStayInTheLog(t *testing.T) {
	ts, _ := newTestServerWithCache(t, cache.NewNop())
	resp, out := putJSON(t, ts, "/v1/profile", map[string]any{"content": map[string]any{"a": 1}, "source_event_ids": []string{"nope"}})
	problem, _ := out["error"].(map[string]any)
	message, _ := problem["message"].(string)
	if resp.StatusCode != http.StatusBadRequest || strings.Contains(message, "SQLSTATE") {
		t.Errorf("profile with a bad source id: %d %q", resp.StatusCode, message)
	}
}
