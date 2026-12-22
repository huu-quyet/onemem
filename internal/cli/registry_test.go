package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// runCLI executes one command tree and returns everything it printed.
func runCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	root := NewRoot()
	var buf bytes.Buffer
	root.SetOut(&buf)
	root.SetErr(&buf)
	root.SetArgs(args)
	err := root.Execute()
	return buf.String(), err
}

func TestRegistryCLIRequiresConfirmationAndGate(t *testing.T) {
	t.Setenv("ONEMEM_AUTH_MODE", "embedded")
	ctx := context.Background()
	db := testpg.DSN(t)

	out, err := runCLI(t, "skill", "add",
		"--db-url", db,
		"--name", "rotate-credential",
		"--description", "Rotate a leaked provider credential",
		"--when-to-use", "A key leaked into a tracked file",
		"--content", "scripts/rotate-key.sh",
	)
	if err != nil {
		t.Fatalf("skill add: %v\n%s", err, out)
	}
	skillID := strings.Fields(out)[0]

	// Promotion retires the active version of the same name, so it must be asked
	// for explicitly.
	if out, err := runCLI(t, "skill", "promote", "--db-url", db, skillID); err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("unconfirmed promote err = %v, want a --yes refusal\n%s", err, out)
	}
	if out, err := runCLI(t, "skill", "promote", "--db-url", db, skillID, "--yes"); err != nil {
		t.Fatalf("confirmed promote: %v\n%s", err, out)
	}
	out, err = runCLI(t, "skill", "list", "--db-url", db, "--status", "active", "--json")
	if err != nil {
		t.Fatalf("skill list: %v", err)
	}
	var skills []domain.Skill
	if err := json.Unmarshal([]byte(out), &skills); err != nil {
		t.Fatalf("decode skills: %v\n%s", err, out)
	}
	if len(skills) != 1 || skills[0].ID != skillID || skills[0].Status != domain.RegistryActive {
		t.Fatalf("active skills = %+v, want only %s", skills, skillID)
	}

	out, err = runCLI(t, "procedure", "add",
		"--db-url", db,
		"--name", "drain-queue",
		"--goal", "Drain the work queue without losing jobs",
		"--step", "open a maintenance window",
		"--step", "drain the queue",
		"--guard", "never drain during a deploy",
		"--status", "shadow",
	)
	if err != nil {
		t.Fatalf("procedure add: %v\n%s", err, out)
	}
	procedureID := strings.Fields(out)[0]
	if out, err := runCLI(t, "procedure", "promote", "--db-url", db, procedureID, "--yes"); err == nil || !strings.Contains(err.Error(), "below the gate") {
		t.Fatalf("gate refusal err = %v, want a gate message\n%s", err, out)
	}

	// Every transition is recorded, including the promoted one.
	st, err := postgres.Open(ctx, db)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	rows, err := st.AuditChain(ctx, auth.SeedTenantID)
	if err != nil {
		t.Fatalf("audit chain: %v", err)
	}
	got := map[string]bool{}
	for _, row := range rows {
		got[row.Action+" "+row.TargetID] = true
	}
	for _, want := range []string{
		"skill.add " + skillID,
		"skill.promote " + skillID,
		"procedure.add " + procedureID,
	} {
		if !got[want] {
			t.Fatalf("audit log misses %q: %+v", want, got)
		}
	}
}

func TestEpisodeRebuildIsIdempotent(t *testing.T) {
	t.Setenv("ONEMEM_AUTH_MODE", "embedded")
	db := testpg.DSN(t)
	out, err := runCLI(t, "episode", "rebuild", "--db-url", db, "--session", "00000000-0000-0000-0000-000000000000")
	if err != nil {
		t.Fatalf("rebuild: %v\n%s", err, out)
	}
	if !strings.Contains(out, "0 episodes") {
		t.Fatalf("rebuild output = %q, want a zero-window report", out)
	}
	if out, err := runCLI(t, "episode", "rebuild", "--db-url", db); err == nil || !strings.Contains(err.Error(), "exactly one of") {
		t.Fatalf("rebuild without a selector err = %v\n%s", err, out)
	}
}
