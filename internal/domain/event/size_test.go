package event_test

import (
	"encoding/json"
	"testing"

	"github.com/huu-quyet/onemem/internal/domain/event"
)

func TestEnvelopeSize(t *testing.T) {
	ev := baseEvent(event.KindNote)
	ev.Content = strPtr("hello")
	size, err := event.EnvelopeSize(ev)
	if err != nil {
		t.Fatalf("EnvelopeSize: %v", err)
	}
	if size <= 0 || size >= event.MaxEnvelopeBytes {
		t.Fatalf("size = %d, want within (0,%d)", size, event.MaxEnvelopeBytes)
	}
	raw, _ := json.Marshal(ev)
	var back event.Event
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("round trip: %v", err)
	}
}

func TestExtraSize(t *testing.T) {
	ev := baseEvent(event.KindNote)
	size, err := event.ExtraSize(ev)
	if err != nil || size != 0 {
		t.Fatalf("empty extra = %d,%v", size, err)
	}
	ev.Extra = map[string]json.RawMessage{"host.turn": json.RawMessage(`1`)}
	size, err = event.ExtraSize(ev)
	if err != nil || size == 0 {
		t.Fatalf("extra = %d,%v", size, err)
	}
}
