package assemble

import (
	"strings"
	"time"
)

// MemoryBlock wraps one memory item so the model can tell memory data from
// instructions. Content is escaped: the wrapper can never be closed early. The
// date is the day the memory became true: when two memories give different
// values, it is the only thing that says which one is current.
func MemoryBlock(kind, id, provenance, content, day string) string {
	var b strings.Builder
	b.WriteString(`<memory kind="`)
	b.WriteString(escapeAttr(kind))
	b.WriteString(`" id="`)
	b.WriteString(escapeAttr(id))
	b.WriteString(`" provenance="`)
	b.WriteString(escapeAttr(provenance))
	if day != "" {
		b.WriteString(`" date="`)
		b.WriteString(escapeAttr(day))
	}
	b.WriteString(`">`)
	b.WriteString("\n")
	b.WriteString(escapeContent(content))
	b.WriteString("\n</memory>")
	return b.String()
}

// dayIn is the calendar day of t in loc, or "" for no time.
func dayIn(t time.Time, loc *time.Location) string {
	if t.IsZero() {
		return ""
	}
	if loc == nil {
		loc = time.UTC
	}
	return t.In(loc).Format(time.DateOnly)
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
