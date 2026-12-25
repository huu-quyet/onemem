package domain

import (
	"strings"
	"testing"
)

// Every key must separate what may differ between two callers, and start with
// the tenant so a purge by prefix reaches it.
func TestCacheKeysSeparateScopes(t *testing.T) {
	base := Scope{TenantID: "acme", UserID: "alice", AgentID: "planner", ScopeKey: "prj_0123456789abcdef"}
	change := map[string]func(*Scope){
		"tenant":  func(s *Scope) { s.TenantID = "other" },
		"user":    func(s *Scope) { s.UserID = "bob" },
		"agent":   func(s *Scope) { s.AgentID = "other" },
		"project": func(s *Scope) { s.ScopeKey = "" },
		"groups":  func(s *Scope) { s.Groups = "/1/ORG1" },
	}
	for name, tc := range map[string]struct {
		key  func(Scope) string
		vary []string
	}{
		"cold": {func(s Scope) string { return ColdCacheKey(s, 7, "sel", 8000, "pv") }, []string{"tenant", "user", "agent", "groups"}},
		"retrieval": {func(s Scope) string { return RetrievalCacheKey(s, "qh", "1", "f", "pv") },
			[]string{"tenant", "user", "project"}},
		"semantic": {func(s Scope) string { return SemanticCacheKey(s, "qh", "1", "f", "pv") },
			[]string{"tenant", "user", "agent", "project"}},
		"extraction": {func(s Scope) string { return ExtractionCacheKey(s, "m", "p1", "pv1", "hash") }, []string{"tenant", "user"}},
	} {
		key := tc.key(base)
		if !strings.HasPrefix(key, "t:acme:u:alice:") {
			t.Errorf("%s key %q does not start with tenant and user", name, key)
		}
		for _, field := range tc.vary {
			other := base
			change[field](&other)
			if tc.key(other) == key {
				t.Errorf("%s key ignores the %s", name, field)
			}
		}
	}
}
