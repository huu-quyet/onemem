package memory

import (
	"bytes"
	"encoding/json"
	"sort"
)

// RenderProfile is the canonical rendering of a typed profile document: one
// bullet per top-level key, keys sorted, so an unchanged document renders the
// same bytes and keeps the provider prefix cache stable.
func RenderProfile(content []byte) string {
	var doc map[string]any
	if err := json.Unmarshal(content, &doc); err != nil {
		return ""
	}
	keys := make([]string, 0, len(doc))
	for k := range doc {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b bytes.Buffer
	for _, k := range keys {
		b.WriteString("- ")
		b.WriteString(k)
		b.WriteString(": ")
		b.WriteString(renderProfileValue(doc[k]))
		b.WriteByte('\n')
	}
	return b.String()
}

func renderProfileValue(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []any:
		parts := make([]string, 0, len(x))
		for _, item := range x {
			parts = append(parts, renderProfileValue(item))
		}
		out, _ := json.Marshal(parts)
		return string(out)
	default:
		out, err := json.Marshal(x)
		if err != nil {
			return ""
		}
		return string(out)
	}
}
