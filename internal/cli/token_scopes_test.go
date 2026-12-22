package cli

import (
	"slices"
	"testing"
)

// TestTokenCreateDefaultScopesExcludeCurate keeps `onemem token create`
// without --scopes from minting a credential that can promote registry rows
// or write notes/decisions.
func TestTokenCreateDefaultScopesExcludeCurate(t *testing.T) {
	got, err := parseTokenScopes("")
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(got, "memory.curate") || slices.Contains(got, "memory.forget") {
		t.Fatalf("default scopes = %v, must not include curate or forget", got)
	}
	if !slices.Equal(got, []string{"memory.read", "memory.write"}) {
		t.Fatalf("default scopes = %v", got)
	}
}

func TestTokenCreateCurateOnlyWhenExplicit(t *testing.T) {
	got, err := parseTokenScopes(" memory.read, memory.curate ,memory.read")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"memory.read", "memory.curate"}) {
		t.Fatalf("scopes = %v", got)
	}
}

func TestTokenCreateRejectsAdminAndUnknownScopes(t *testing.T) {
	for _, list := range []string{"memory.admin", "memory.read,memory.admin", "memory.wrte", ","} {
		if _, err := parseTokenScopes(list); err == nil {
			t.Fatalf("parseTokenScopes(%q) accepted", list)
		}
	}
}
