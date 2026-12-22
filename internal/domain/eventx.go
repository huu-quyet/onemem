package domain

import (
	"encoding/json"
	"strings"

	"github.com/huu-quyet/onemem/internal/domain/event"
)

// ExtraString reads a JSON string from an event's extra map. It is used for the
// reserved x-exp namespace, whose values adapters send and the hub validates.
func ExtraString(ev *event.Event, key string) string {
	raw, ok := ev.Extra[key]
	if !ok {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	return strings.TrimSpace(s)
}

// ExtraJSON decodes a JSON value from an event's extra map into dst.
func ExtraJSON(ev *event.Event, key string, dst any) bool {
	raw, ok := ev.Extra[key]
	if !ok {
		return false
	}
	return json.Unmarshal(raw, dst) == nil
}

// IsUUID reports whether s is a canonical uuid string. It guards text-to-uuid
// casts so a malformed client value degrades to empty instead of failing a
// whole batch.
func IsUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, r := range s {
		switch i {
		case 8, 13, 18, 23:
			if r != '-' {
				return false
			}
		default:
			if (r < '0' || r > '9') && (r < 'a' || r > 'f') && (r < 'A' || r > 'F') {
				return false
			}
		}
	}
	return true
}

// NullIfEmpty maps an empty string to a SQL NULL argument.
func NullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
