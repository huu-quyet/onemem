package event

import (
	"regexp"
	"strings"
)

var (
	emailRe = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	// Vietnamese mobile numbers with optional separators; kept tight enough to
	// avoid matching ids, ports and dates.
	phoneRe = regexp.MustCompile(`(?:\+84|0)(?:[ .-]?\d){9,10}\b`)
)

// Redact masks email, phone and credential values outside fenced/inline code.
// It is idempotent: running it twice yields the same text. Returned kinds are
// stable and unique, suitable for privacy.pii.
func Redact(text string) (string, []string) {
	if text == "" {
		return text, nil
	}
	seen := map[string]bool{}
	var kinds []string
	add := func(k string) {
		if !seen[k] {
			seen[k] = true
			kinds = append(kinds, k)
		}
	}

	var out strings.Builder
	inFence := false
	for _, line := range strings.SplitAfter(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
			out.WriteString(line)
			continue
		}
		if inFence {
			out.WriteString(line)
			continue
		}
		out.WriteString(redactLine(line, add))
	}
	return out.String(), kinds
}

// redactLine masks prose but leaves `inline code` untouched.
func redactLine(line string, add func(string)) string {
	parts := strings.Split(line, "`")
	for i, part := range parts {
		if i%2 == 1 {
			continue // inside backticks
		}
		parts[i] = redactPlain(part, add)
	}
	return strings.Join(parts, "`")
}

func redactPlain(s string, add func(string)) string {
	if _, ok := DetectSecret(s); ok {
		s = maskSecrets(s)
		add("credential")
	}
	if emailRe.MatchString(s) {
		s = emailRe.ReplaceAllString(s, "[redacted:email]")
		add("email")
	}
	if phoneRe.MatchString(s) {
		s = phoneRe.ReplaceAllString(s, "[redacted:phone]")
		add("phone")
	}
	return s
}

func maskSecrets(s string) string {
	for _, p := range secretPatterns {
		s = p.re.ReplaceAllString(s, "[redacted:credential]")
	}
	return s
}
