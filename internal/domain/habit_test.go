package domain

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/huu-quyet/onemem/internal/domain/event"
)

func TestEventEntitiesKeepsTheValidOnes(t *testing.T) {
	raw, _ := json.Marshal([]Entity{
		{Kind: "collaborator", Type: "user", ID: "42", Name: "  Lan \n Anh ", Alias: "lan anh"},
		{Kind: "Bad Kind", ID: "1"},
		{Kind: "workspace"},
		{Kind: "workspace", ID: "7", Name: strings.Repeat("x", 201)},
		{Kind: "tool_usage", ID: "export"},
	})
	got := EventEntities(&event.Event{Extra: map[string]json.RawMessage{EntitiesKey: raw}})
	if len(got) != 2 || got[0].Name != "Lan Anh" || got[0].Alias != "" || got[1].Name != "export" {
		t.Errorf("entities = %+v", got)
	}

	many := make([]Entity, MaxEntities+5)
	for i := range many {
		many[i] = Entity{Kind: "tool_usage", ID: strings.Repeat("a", i+1)}
	}
	raw, _ = json.Marshal(many)
	if got := EventEntities(&event.Event{Extra: map[string]json.RawMessage{EntitiesKey: raw}}); len(got) != MaxEntities {
		t.Errorf("kept %d entities, want %d", len(got), MaxEntities)
	}
}
