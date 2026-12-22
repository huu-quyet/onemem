package assemble

import (
	"strings"
)

// MemoryBlock wraps one memory item so the model can tell memory data from
// instructions. Content is escaped: the wrapper can never be closed early.
func MemoryBlock(kind, id, provenance, content string) string {
	var b strings.Builder
	b.WriteString(`<memory kind="`)
	b.WriteString(escapeAttr(kind))
	b.WriteString(`" id="`)
	b.WriteString(escapeAttr(id))
	b.WriteString(`" provenance="`)
	b.WriteString(escapeAttr(provenance))
	b.WriteString(`">`)
	b.WriteString("\n")
	b.WriteString(escapeContent(content))
	b.WriteString("\n</memory>")
	return b.String()
}

// escapeAttr strips quotes and control characters from wrapper attributes.
func escapeAttr(s string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case '"', '\'', '<', '>', '\n', '\r', '\t':
			return '_'
		}
		if r < 0x20 {
			return -1
		}
		return r
	}, s)
}

// escapeContent keeps the wrapper intact and removes control characters.
func escapeContent(s string) string {
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, ">", "&gt;")
	return strings.Map(func(r rune) rune {
		switch r {
		case '\n', '\t':
			return r
		}
		if r < 0x20 {
			return ' '
		}
		return r
	}, s)
}
