package event

import "regexp"

// secretPattern matches credentials that must never reach the journal. The
// order matters: the first hit names the kind for logs.
var secretPatterns = []struct {
	label string
	re    *regexp.Regexp
}{
	{"openai_key", regexp.MustCompile(`sk-[A-Za-z0-9_-]{20,}`)},
	{"github_pat", regexp.MustCompile(`ghp_[A-Za-z0-9]{20,}`)},
	{"aws_access_key", regexp.MustCompile(`AKIA[0-9A-Z]{16}`)},
	{"private_key", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`)},
	{"jwt", regexp.MustCompile(`eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`)},
}

// DetectSecret returns the kind of credential found in text, if any. It never
// returns the matched value so callers can log safely.
func DetectSecret(text string) (kind string, found bool) {
	if text == "" {
		return "", false
	}
	for _, p := range secretPatterns {
		if p.re.MatchString(text) {
			return p.label, true
		}
	}
	return "", false
}

// SecretInEvent scans the free-text fields of an event. Structural fields such
// as ids and hashes are intentionally excluded: they are validated, not
// scanned.
func SecretInEvent(ev *Event) (field, kind string, found bool) {
	if ev.Content != nil {
		if k, ok := DetectSecret(*ev.Content); ok {
			return "content", k, true
		}
	}
	if ev.Tool != nil && len(ev.Tool.Input) > 0 {
		if k, ok := DetectSecret(string(ev.Tool.Input)); ok {
			return "tool.input", k, true
		}
	}
	if ev.Compaction != nil && ev.Compaction.Summary != nil {
		if k, ok := DetectSecret(*ev.Compaction.Summary); ok {
			return "compaction.summary", k, true
		}
	}
	if ev.Decision != nil && ev.Decision.Rationale != "" {
		if k, ok := DetectSecret(ev.Decision.Rationale); ok {
			return "decision.rationale", k, true
		}
	}
	return "", "", false
}
