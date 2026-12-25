package domain

import (
	"strings"
	"testing"
)

func TestNewGroupRefs(t *testing.T) {
	a, err := NewGroupRefs([]string{"/1/ORG1/TEAM", "/1/ORG1", "/1/ORG1/TEAM"})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := NewGroupRefs([]string{"/1/ORG1", "/1/ORG1/TEAM"})
	if a != b {
		t.Errorf("the same groups give %q and %q", a, b)
	}
	if !a.Has("/1/ORG1") || a.Has("/1") || a.Has("ORG1") || a.Has("") {
		t.Errorf("%q matches a part of a ref", a)
	}
	if none, err := NewGroupRefs(nil); err != nil || none != "" || none.Has("") {
		t.Errorf("no groups = %q, %v", none, err)
	}
	for _, bad := range []string{"", "a b", "a\tb", "nhóm", strings.Repeat("a", 201)} {
		if _, err := NewGroupRefs([]string{"ok", bad}); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestNewOwnerGroup(t *testing.T) {
	o, err := NewOwner(OwnerGroup, "planner", "/1/ORG1")
	if err != nil || o != (Owner{Kind: OwnerGroup, GroupRef: "/1/ORG1"}) || !o.Shared() {
		t.Errorf("owner = %+v, %v", o, err)
	}
	for _, kind := range []string{"", OwnerUser, OwnerAgent, OwnerTenant} {
		if _, err := NewOwner(kind, "planner", "/1/ORG1"); err == nil {
			t.Errorf("owner %q accepted a group it would not keep", kind)
		}
	}
	if _, err := NewOwner(OwnerGroup, "planner", ""); err == nil {
		t.Error("accepted a group owner without a group")
	}
}
