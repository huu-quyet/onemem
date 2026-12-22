package event

import "encoding/json"

// EnvelopeSize measures the serialized event without its content payload,
// which is the budget enforced by docs/event-envelope.md §1 (8 KiB).
func EnvelopeSize(ev *Event) (int, error) {
	clone := *ev
	clone.Content = nil
	raw, err := json.Marshal(clone)
	if err != nil {
		return 0, err
	}
	return len(raw), nil
}

// ExtraSize measures the serialized extra map; it has its own 8 KiB budget.
func ExtraSize(ev *Event) (int, error) {
	if len(ev.Extra) == 0 {
		return 0, nil
	}
	raw, err := json.Marshal(ev.Extra)
	if err != nil {
		return 0, err
	}
	return len(raw), nil
}
