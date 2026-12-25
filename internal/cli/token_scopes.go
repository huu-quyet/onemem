package cli

import (
	"fmt"
	"strings"
)

// defaultTokenScopes is what `onemem token create` grants without --scopes.
// It is deliberately the agent/adapter set: capture and recall only.
// memory.curate (notes, decisions, skill/procedure promotion), memory.share
// (agent- and tenant-owned skills and procedures) and memory.forget must be requested explicitly so an adapter token can never
// approve memory on its own.
var defaultTokenScopes = []string{"memory.read", "memory.write"}

// grantableTokenScopes are the scopes an API token may carry. memory.admin is
// absent on purpose: it is a CLI-only capability and, because it implies
// every other scope, granting it to a bearer token would bypass the curate
// gate over HTTP.
var grantableTokenScopes = map[string]bool{
	"memory.read":     true,
	"memory.write":    true,
	"memory.forget":   true,
	"memory.curate":   true,
	"memory.share":    true,
	"memory.delegate": true,
}

// parseTokenScopes resolves the --scopes flag. An empty flag yields the
// default set; any unknown or non-grantable scope is an error rather than a
// silently ignored entry.
func parseTokenScopes(list string) ([]string, error) {
	if strings.TrimSpace(list) == "" {
		return append([]string(nil), defaultTokenScopes...), nil
	}
	seen := map[string]bool{}
	var out []string
	for _, part := range strings.Split(list, ",") {
		scope := strings.TrimSpace(part)
		if scope == "" || seen[scope] {
			continue
		}
		if !grantableTokenScopes[scope] {
			return nil, fmt.Errorf("scope %q cannot be granted to an API token (allowed: memory.read, memory.write, memory.forget, memory.curate, memory.share, memory.delegate)", scope)
		}
		seen[scope] = true
		out = append(out, scope)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("--scopes lists no scope")
	}
	return out, nil
}
