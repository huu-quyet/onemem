package cli

import (
	"strings"
	"testing"

	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// The commands work outside hub-managed mode: a federated tenant may have no other
// place to keep memberships.
func TestGroupCLI(t *testing.T) {
	t.Setenv("ONEMEM_AUTH_MODE", "embedded")
	db := testpg.DSN(t)
	run := func(args ...string) (string, error) {
		t.Helper()
		return runCLI(t, append(args, "--db-url", db)...)
	}
	must := func(args ...string) string {
		t.Helper()
		out, err := run(args...)
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		return out
	}
	addSkill := []string{"skill", "add", "--owner", "group", "--owner-group", "/1/ORG1",
		"--name", "deploy", "--description", "d", "--when-to-use", "w", "--content", "c"}

	must("group", "create", "--ref", "/1/ORG1", "--name", "Org 1")
	if _, err := run(addSkill...); err == nil || !strings.Contains(err.Error(), "group_not_found") {
		t.Errorf("a user outside the group adds a skill to it: %v", err)
	}
	must("group", "add-member", "--ref", "/1/ORG1", "--user", "local")
	must(addSkill...)
	if out := must("group", "list"); !strings.Contains(out, "/1/ORG1  Org 1  skills=1 procedures=0  members: local") {
		t.Errorf("list = %q", out)
	}
	if out := must("skill", "list"); !strings.Contains(out, "deploy") {
		t.Errorf("a member does not list the skill: %q", out)
	}
	must("group", "remove-member", "--ref", "/1/ORG1", "--user", "local")
	if out := must("skill", "list"); strings.Contains(out, "deploy") {
		t.Errorf("a former member lists the skill: %q", out)
	}
	if _, err := run("group", "delete", "--ref", "/1/ORG1"); err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Errorf("deleted without --yes: %v", err)
	}
	if out := must("group", "delete", "--ref", "/1/ORG1", "--yes"); !strings.Contains(out, "1 skill versions") {
		t.Errorf("delete = %q", out)
	}
	if out := must("group", "list"); !strings.Contains(out, "no groups") {
		t.Errorf("after the deletion: %q", out)
	}
}
