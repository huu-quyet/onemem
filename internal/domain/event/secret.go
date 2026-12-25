package event

import (
	"encoding/json"
	"maps"
	"regexp"
	"slices"
)

// secretPattern matches credentials that must never reach the journal. The
// order matters: the first hit names the kind for logs.
var secretPatterns = []struct {
	label string
	re    *regexp.Regexp
}{
	{"openai_key", regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{20,}`)},
	{"github_pat", regexp.MustCompile(`\bghp_[A-Za-z0-9]{20,}`)},
	{"aws_access_key", regexp.MustCompile(`\bAKIA[0-9A-Z]{16}`)},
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

// SecretInEvent scans every string of the event, keys included, because the
// journal stores all of them. Ids and hashes match no pattern. The returned path
// names the field that holds the credential, never the credential.
func SecretInEvent(ev *Event) (field, kind string, found bool) {
	raw, err := json.Marshal(ev)
	if err != nil {
		return "", "", false // An event that cannot be encoded cannot be stored.
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return "", "", false
	}
	return secretIn("", doc)
}

func secretIn(path string, value any) (field, kind string, found bool) {
	switch v := value.(type) {
	case string:
		kind, found = DetectSecret(v)
		return path, kind, found
	case []any:
		for _, item := range v {
			if field, kind, found = secretIn(path, item); found {
				return field, kind, true
			}
		}
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(v)) {
			if kind, found = DetectSecret(key); found {
				return path, kind, true
			}
			child := key
			if path != "" {
				child = path + "." + key
			}
			if field, kind, found = secretIn(child, v[key]); found {
				return field, kind, true
			}
		}
	}
	return "", "", false
}
