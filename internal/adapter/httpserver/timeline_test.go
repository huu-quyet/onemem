package httpserver

import (
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
)

func TestTimeline(t *testing.T) {
	f := newRegistryFixture(t)
	const colleague = "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9cef"
	if _, err := f.db.Exec(`INSERT INTO users (id, tenant_id, external_ref) VALUES ($1, $2, 'colleague')`, colleague, auth.SeedTenantID); err != nil {
		t.Fatal(err)
	}
	f.asOwner(t)
	retain := func(body map[string]any) string {
		t.Helper()
		status, out := registryDo(t, f.ts, http.MethodPost, "/v1/memories", body)
		if status != http.StatusOK {
			t.Fatalf("retain %v: %d %v", body, status, out)
		}
		return out["session_id"].(string)
	}
	get := func(path string, want int) map[string]any {
		t.Helper()
		status, out := registryDo(t, f.ts, http.MethodGet, path, nil)
		if status != want {
			t.Fatalf("GET %s = %d %v, want %d", path, status, out, want)
		}
		return out
	}
	list := func(out map[string]any, key string) []map[string]any {
		var rows []map[string]any
		for _, row := range out[key].([]any) {
			rows = append(rows, row.(map[string]any))
		}
		return rows
	}

	retain(map[string]any{"session_id": "older", "content": "hi"})
	id := retain(map[string]any{"session_id": "chat", "turn_id": "t1", "run_id": "main", "content": "first question"})
	retain(map[string]any{"session_id": "chat", "turn_id": "t1", "run_id": "sub", "parent_run_id": "main", "messages": []map[string]any{
		{"role": "assistant", "content": "looking it up"}, {"role": "assistant", "content": "found it"},
	}})
	retain(map[string]any{"session_id": "chat", "turn_id": "t2", "run_id": "main-2", "content": "second question"})

	t.Run("sessions page by time", func(t *testing.T) {
		first := get("/v1/sessions?limit=1", http.StatusOK)
		rows := list(first, "sessions")
		if len(rows) != 1 || rows[0]["id"] != id {
			t.Fatalf("first page = %v, want the newest session", rows)
		}
		second := list(get("/v1/sessions?limit=1&cursor="+first["next_cursor"].(string), http.StatusOK), "sessions")
		if len(second) != 1 || second[0]["host_session_id"] != "older" {
			t.Errorf("second page = %v, want the older session", second)
		}
		later := url.QueryEscape(time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		if rows := list(get("/v1/sessions?from="+later, http.StatusOK), "sessions"); len(rows) != 0 {
			t.Errorf("%d sessions start in the future", len(rows))
		}
		get("/v1/sessions?cursor=nonsense", http.StatusBadRequest)
		get("/v1/sessions?from=yesterday", http.StatusBadRequest)
	})

	t.Run("runs of a session", func(t *testing.T) {
		rows := list(get("/v1/sessions/"+id+"/runs", http.StatusOK), "runs")
		if len(rows) != 3 {
			t.Fatalf("%d runs, want 3: %v", len(rows), rows)
		}
		sub := rows[1]
		if sub["run_id"] != "sub" || sub["parent_run_id"] != "main" || sub["turn_id"] != "t1" || sub["events"] != 2.0 {
			t.Errorf("sub run = %v", sub)
		}
		page := get("/v1/sessions/"+id+"/runs?limit=2", http.StatusOK)
		next := list(get("/v1/sessions/"+id+"/runs?limit=2&after_seq="+toString(page["next_after_seq"]), http.StatusOK), "runs")
		if len(next) != 1 || next[0]["run_id"] != "main-2" {
			t.Errorf("second page = %v, want main-2 only", next)
		}
	})

	t.Run("events of a run", func(t *testing.T) {
		rows := list(get("/v1/sessions/"+id+"/events?run_id=sub", http.StatusOK), "events")
		if len(rows) != 2 || rows[1]["content"] != "found it" {
			t.Errorf("events = %v", rows)
		}
		page := get("/v1/sessions/"+id+"/events?limit=2", http.StatusOK)
		rest := list(get("/v1/sessions/"+id+"/events?after_seq="+toString(page["next_after_seq"]), http.StatusOK), "events")
		if len(rest) != 3 {
			t.Errorf("%d events after the first two, want 3", len(rest))
		}
	})

	t.Run("a colleague sees none of it", func(t *testing.T) {
		f.asTenant(t, auth.SeedTenantID, colleague)
		defer f.asOwner(t)
		get("/v1/sessions/"+id+"/events", http.StatusNotFound)
		get("/v1/sessions/"+id+"/runs", http.StatusNotFound)
		if rows := list(get("/v1/sessions", http.StatusOK), "sessions"); len(rows) != 0 {
			t.Errorf("a colleague lists %d sessions", len(rows))
		}
	})

	t.Run("a parent needs a run", func(t *testing.T) {
		status, _ := registryDo(t, f.ts, http.MethodPost, "/v1/memories", map[string]any{"content": "x", "parent_run_id": "main"})
		if status != http.StatusUnprocessableEntity {
			t.Errorf("status = %d, want 422", status)
		}
	})
}

func toString(v any) string { return strconv.FormatFloat(v.(float64), 'f', -1, 64) }
