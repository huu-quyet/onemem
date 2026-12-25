package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/huu-quyet/onemem/internal/platform/config"
)

// TestHabitEval replays a month of turns through the public API and checks the
// ranking against the true frequencies: after the turns, after every turn was
// sent again, and after the leading entity was forgotten.
func TestHabitEval(t *testing.T) {
	h := newLimitedHarness(t, config.Config{})
	people := []string{"Lan", "Minh", "Hoa", "Tuan", "Vy", "Khoa", "Nga"}
	turns := 0
	send := func() {
		t.Helper()
		turns = 0
		for rank, name := range people {
			for n := range 2 * (len(people) - rank) {
				turns++
				turn := fmt.Sprintf("%s-%d", name, n)
				status, body := h.do(http.MethodPost, "/v1/memories", map[string]any{
					"agent_id": "tasks", "session_id": "chat", "turn_id": turn,
					"messages": []map[string]string{{"id": turn, "role": "user", "content": "please follow up"}},
					"entities": []map[string]string{
						{"kind": "collaborator", "type": "user", "id": fmt.Sprint(rank), "name": name},
						{"kind": "tool_usage", "type": "tool", "id": "search_tasks"},
					},
				})
				if status != http.StatusOK {
					t.Fatalf("retain %d: %s", status, body)
				}
			}
		}
	}
	type habit struct {
		Name  string `json:"name"`
		Count int    `json:"count"`
	}
	habits := func(query string) []habit {
		t.Helper()
		status, body := h.do(http.MethodGet, "/v1/habits?"+query, nil)
		var out struct {
			Habits []habit `json:"habits"`
		}
		if err := json.Unmarshal(body, &out); err != nil || status != http.StatusOK {
			t.Fatalf("habits %d: %s", status, body)
		}
		return out.Habits
	}
	check := func(stage string, want []string) {
		t.Helper()
		var got []string
		for _, row := range habits("kind=collaborator&limit=3") {
			got = append(got, row.Name)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: top 3 = %v, want %v", stage, got, want)
		}
		status, body := h.do(http.MethodPost, "/v1/recall", map[string]any{
			"query": "who should get this task?", "kinds": []string{"habit"}, "include_context": true,
		})
		var res recallResponse
		if err := json.Unmarshal(body, &res); err != nil || status != http.StatusOK {
			t.Fatalf("%s: recall %d: %s", stage, status, body)
		}
		if line := "Frequent collaborator: " + strings.Join(want, ", "); !strings.Contains(res.Context.Rendered, line) {
			t.Errorf("%s: context lacks %q:\n%s", stage, line, res.Context.Rendered)
		}
	}

	send()
	check("after the turns", people[:3])
	send()
	check("after a replay", people[:3])
	if got := habits("kind=tool_usage"); len(got) != 1 || got[0].Count != turns {
		t.Errorf("tool usage = %+v, want one entity with %d turns", got, turns)
	}
	if status, body := h.do(http.MethodPost, "/v1/forget", map[string]any{"selector": map[string]any{"query": people[0]}, "dry_run": false}); status != http.StatusOK {
		t.Fatalf("forget %d: %s", status, body)
	}
	check("after a forget", people[1:4])

	for _, query := range []string{"min_count=0", "since=yesterday", "scope_key=acme"} {
		if status, _ := h.do(http.MethodGet, "/v1/habits?"+query, nil); status != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", query, status)
		}
	}
	status, _ := h.do(http.MethodPost, "/v1/memories", map[string]any{"content": "x", "entities": []map[string]string{{"kind": "Not Valid", "id": "1"}}})
	if status != http.StatusBadRequest {
		t.Errorf("an invalid entity was accepted: %d", status)
	}
}
