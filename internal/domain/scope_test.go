package domain

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain/event"
)

// A recall takes exactly the turn and run ids that an event can carry, or the two
// could not be joined.
func TestHostRefsMatchTheEventEnvelope(t *testing.T) {
	for ref, want := range map[string]bool{
		"": true, "turn_02": true, "a.b:c/d-1": true, strings.Repeat("x", 128): true,
		strings.Repeat("x", 129): false, "has space": false, "lượt-1": false, "a\n": false, "a\x00": false,
		"ghp_" + strings.Repeat("c", 24): false,
	} {
		if got := ValidHostRef(ref); got != want {
			t.Errorf("ValidHostRef(%q) = %v, want %v", ref, got, want)
		}
		content := "hi"
		raw, err := json.Marshal(event.Event{
			SchemaVersion: 1, EventID: event.NewUUIDv7(), TenantID: event.NewUUIDv7(), UserID: event.NewUUIDv7(),
			AgentID: "planner", SessionID: event.NewUUIDv7(), TurnID: ref, RunID: ref, Kind: event.KindNote,
			Ts: time.Now().UTC().Format(time.RFC3339Nano), Content: &content, Provenance: event.Provenance{Adapter: "test/unit"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := event.Parse(raw, event.Options{}); (err == nil) != want {
			t.Errorf("an event with the id %q: %v, want accepted = %v", ref, err, want)
		}
	}
}
