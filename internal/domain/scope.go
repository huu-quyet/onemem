package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/huu-quyet/onemem/internal/domain/event"
)

// scopeKeyPattern bounds what the store accepts as a project key. The server
// never sees a raw path: adapters hash (cwd, git remote) and send the result.
var scopeKeyPattern = regexp.MustCompile(`^prj_[0-9a-f]{16}$`)

var hostRefPattern = regexp.MustCompile(`^[A-Za-z0-9._:/-]{1,128}$`)

// ProjectScopeKey derives the stable project key from an adapter's working
// directory and git origin remote. Only the hash leaves the machine, so one
// project maps to one key across sessions without storing a filesystem path.
func ProjectScopeKey(cwd, gitRemote string) string {
	norm := strings.ReplaceAll(filepath.Clean(cwd), `\`, "/")
	norm = strings.ToLower(strings.TrimSuffix(norm, "/"))
	sum := sha256.Sum256([]byte(strings.TrimSpace(gitRemote) + "\x00" + norm))
	return "prj_" + hex.EncodeToString(sum[:8])
}

// ValidateScopeKey reports whether key is empty or a well-formed project key.
// A caller-supplied path or arbitrary string is rejected rather than stored.
func ValidateScopeKey(key string) bool {
	return key == "" || scopeKeyPattern.MatchString(key)
}

// ValidHostRef reports whether ref is empty or an id the journal accepts for a
// turn or a run: host_ref in the event schema, and not a credential.
func ValidHostRef(ref string) bool {
	if ref == "" {
		return true
	}
	_, secret := event.DetectSecret(ref)
	return !secret && hostRefPattern.MatchString(ref)
}

// EventScopeKey is the project key an event carries in x-exp.scope_key, or ""
// when it carries none or a malformed one. A malformed key is dropped rather
// than stored: the row then stays user-scoped instead of failing the write on
// the scope_key CHECK constraint.
func EventScopeKey(ev *event.Event) string {
	key := ExtraString(ev, "x-exp.scope_key")
	if key == "" || !scopeKeyPattern.MatchString(key) {
		return ""
	}
	return key
}

// RowScope maps a project key onto the (scope, scope_key) pair a fact,
// decision or lesson row is written with.
func RowScope(scopeKey string) (string, string) {
	if scopeKey == "" {
		return "user", ""
	}
	return "project", scopeKey
}

// ResolveScopeKey picks the project key of a row derived from several events
// (an accepted candidate). The row is project-scoped only when its sources
// name exactly one well-formed key; sources from several projects describe
// something that spans them, so the row stays user-scoped.
func ResolveScopeKey(keys []string) string {
	found := ""
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if k == "" || !scopeKeyPattern.MatchString(k) {
			continue
		}
		if found != "" && found != k {
			return ""
		}
		found = k
	}
	return found
}
