package storetest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
)

// RunRegistry exercises the skill/procedure registry contract: versioning, the
// single-active invariant, the shadow promotion gate, run counters, and the
// deterministic episode projection.
func RunRegistry(t *testing.T, open Factory) {
	t.Helper()
	ctx := context.Background()
	scope := scopeFor("claude-code")

	t.Run("skill versions", func(t *testing.T) {
		st := open(t)
		first, err := st.PutSkill(ctx, scope, domain.SkillInput{
			Name:        "rotate-billing-key",
			Description: "Rotate the billing API key without downtime.",
			WhenToUse:   "when a key leaks or the rotation window opens",
			Content:     "run scripts/rotate-key.sh",
			Tags:        []string{"billing", "secret"},
			AgentIDs:    []string{"claude-code"},
			Domains:     []string{"billing"},
		})
		if err != nil {
			t.Fatalf("put skill: %v", err)
		}
		if first.Version != 1 || first.Status != domain.RegistryDraft {
			t.Fatalf("first version = %d status %q", first.Version, first.Status)
		}
		if !equalStrings(first.AgentIDs, []string{"claude-code"}) ||
			!equalStrings(first.Domains, []string{"billing"}) ||
			!equalStrings(first.Tags, []string{"billing", "secret"}) {
			t.Fatalf("arrays did not round-trip: %+v", first)
		}

		second, err := st.PutSkill(ctx, scope, domain.SkillInput{
			Name:        "rotate-billing-key",
			Description: "Rotate the billing API key in two steps.",
			WhenToUse:   "when a key leaks",
			Content:     "run scripts/rotate-key.sh --fast",
			AgentIDs:    []string{"claude-code", "codex"},
			Domains:     []string{"billing"},
		})
		if err != nil {
			t.Fatalf("put skill version 2: %v", err)
		}
		if second.Version != 2 || second.SupersedesID != first.ID {
			t.Fatalf("second version = %d supersedes %q, want 2 / %q",
				second.Version, second.SupersedesID, first.ID)
		}

		read, err := st.SkillByID(ctx, scope, second.ID)
		if err != nil {
			t.Fatalf("read skill: %v", err)
		}
		if read.Content != second.Content || read.Name != "rotate-billing-key" {
			t.Fatalf("read back = %+v", read)
		}
	})

	t.Run("one active skill per name", func(t *testing.T) {
		st := open(t)
		v1, err := st.PutSkill(ctx, scope, domain.SkillInput{
			Name: "one-active", Description: "d", WhenToUse: "w", Content: "c",
		})
		if err != nil {
			t.Fatalf("put: %v", err)
		}
		v2, err := st.PutSkill(ctx, scope, domain.SkillInput{
			Name: "one-active", Description: "d2", WhenToUse: "w", Content: "c2",
		})
		if err != nil {
			t.Fatalf("put v2: %v", err)
		}
		if _, err := st.PromoteSkill(ctx, scope, v1.ID); err != nil {
			t.Fatalf("promote v1: %v", err)
		}
		if _, err := st.PromoteSkill(ctx, scope, v2.ID); err != nil {
			t.Fatalf("promote v2: %v", err)
		}
		old, err := st.SkillByID(ctx, scope, v1.ID)
		if err != nil {
			t.Fatalf("read v1: %v", err)
		}
		if old.Status != domain.RegistryDeprecated {
			t.Fatalf("v1 status = %q, want deprecated", old.Status)
		}
		list, err := st.ListSkills(ctx, scope, domain.RegistryQuery{
			Name:     "one-active",
			Statuses: []string{domain.RegistryActive},
		})
		if err != nil {
			t.Fatalf("list active: %v", err)
		}
		if len(list) != 1 || list[0].ID != v2.ID {
			t.Fatalf("active list = %+v, want only %q", list, v2.ID)
		}
		if _, err := st.PromoteSkill(ctx, scope, v1.ID); !errors.Is(err, domain.ErrBadRegistryState) {
			t.Fatalf("reactivating a deprecated skill = %v, want bad_registry_state", err)
		}
	})

	t.Run("procedure round trip", func(t *testing.T) {
		st := open(t)
		p, err := st.PutProcedure(ctx, scope, domain.ProcedureInput{
			Name:            "rotate-key-runbook",
			Goal:            "Rotate the billing API key safely.",
			Steps:           []string{"drain the worker", "rotate the secret", "restart the worker"},
			Preconditions:   []string{"a maintenance window is open"},
			SuccessCriteria: []string{"a request succeeds with the new key"},
			Guards:          []string{"never delete the old key before the new one works"},
			Branches:        []string{"if the worker does not drain, abort"},
			Domains:         []string{"billing"},
			Agents:          []string{"claude-code"},
			Status:          domain.RegistryShadow,
		})
		if err != nil {
			t.Fatalf("put procedure: %v", err)
		}
		if p.Status != domain.RegistryShadow || p.Version != 1 {
			t.Fatalf("procedure = %+v", p)
		}
		if !equalStrings(p.Guards, []string{"never delete the old key before the new one works"}) ||
			!equalStrings(p.Branches, []string{"if the worker does not drain, abort"}) ||
			!equalStrings(p.Steps, []string{"drain the worker", "rotate the secret", "restart the worker"}) {
			t.Fatalf("procedure arrays did not round-trip: %+v", p)
		}

		read, err := st.ProcedureByID(ctx, scope, p.ID)
		if err != nil {
			t.Fatalf("read procedure: %v", err)
		}
		if read.Goal != p.Goal || !equalStrings(read.Domains, p.Domains) {
			t.Fatalf("read back = %+v", read)
		}
	})

	t.Run("promotion gate", func(t *testing.T) {
		st := open(t)
		p, err := st.PutProcedure(ctx, scope, domain.ProcedureInput{
			Name: "gate", Goal: "g", Steps: []string{"s"}, Status: domain.RegistryShadow,
		})
		if err != nil {
			t.Fatalf("put: %v", err)
		}
		if _, err := st.PromoteProcedure(ctx, scope, p.ID, domain.PromoteGate{MinRuns: 2, MinRate: 0.8}); !errors.Is(err, domain.ErrBadRegistryState) {
			t.Fatalf("promote without evidence = %v, want bad_registry_state", err)
		}

		for i := 0; i < 2; i++ {
			run, err := st.StartProcedureRun(ctx, scope, domain.ProcedureRunInput{ProcedureID: p.ID})
			if err != nil {
				t.Fatalf("start run %d: %v", i, err)
			}
			if run.Status != "running" {
				t.Fatalf("run status = %q", run.Status)
			}
			if _, err := st.FinishProcedureRun(ctx, scope, run.ID, domain.ProcedureRunFinish{
				Status: "succeeded",
			}); err != nil {
				t.Fatalf("finish run %d: %v", i, err)
			}
		}

		shadow, err := st.ProcedureByID(ctx, scope, p.ID)
		if err != nil {
			t.Fatalf("read shadow: %v", err)
		}
		if shadow.ShadowRuns != 2 || shadow.ShadowSuccessRate != 1 {
			t.Fatalf("shadow counters = %d runs at %.2f", shadow.ShadowRuns, shadow.ShadowSuccessRate)
		}

		active, err := st.PromoteProcedure(ctx, scope, p.ID, domain.PromoteGate{MinRuns: 2, MinRate: 0.8})
		if err != nil {
			t.Fatalf("promote with evidence: %v", err)
		}
		if active.Status != domain.RegistryActive {
			t.Fatalf("promoted status = %q", active.Status)
		}
	})

	t.Run("a draft cannot skip shadow under a non-zero gate", func(t *testing.T) {
		st := open(t)
		p, err := st.PutProcedure(ctx, scope, domain.ProcedureInput{
			Name: "skip-shadow", Goal: "g", Steps: []string{"s"},
		})
		if err != nil {
			t.Fatalf("put: %v", err)
		}
		if p.Status != domain.RegistryDraft {
			t.Fatalf("new procedure status = %q, want draft", p.Status)
		}
		if _, err := st.PromoteProcedure(ctx, scope, p.ID, domain.PromoteGate{MinRuns: 1, MinRate: 0}); !errors.Is(err, domain.ErrBadRegistryState) {
			t.Fatalf("promote draft past a 1-run gate: err = %v, want ErrBadRegistryState", err)
		}
		after, err := st.ProcedureByID(ctx, scope, p.ID)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if after.Status != domain.RegistryDraft {
			t.Fatalf("status after refused promote = %q, want draft", after.Status)
		}
	})

	t.Run("runs stop moving counters once active", func(t *testing.T) {
		st := open(t)
		p, err := st.PutProcedure(ctx, scope, domain.ProcedureInput{
			Name: "counters", Goal: "g", Steps: []string{"s"},
		})
		if err != nil {
			t.Fatalf("put: %v", err)
		}
		if _, err := st.PromoteProcedure(ctx, scope, p.ID, domain.PromoteGate{}); err != nil {
			t.Fatalf("promote draft: %v", err)
		}
		run, err := st.StartProcedureRun(ctx, scope, domain.ProcedureRunInput{
			ProcedureID: p.ID,
			EventIDs:    []string{"0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c02"},
		})
		if err != nil {
			t.Fatalf("start: %v", err)
		}
		finished, err := st.FinishProcedureRun(ctx, scope, run.ID, domain.ProcedureRunFinish{
			Status:  "failed",
			Outcome: []byte(`{"reason":"timeout"}`),
		})
		if err != nil {
			t.Fatalf("finish: %v", err)
		}
		if finished.Status != "failed" || len(finished.Outcome) == 0 {
			t.Fatalf("finished run = %+v", finished)
		}
		if !equalStrings(finished.EventIDs, []string{"0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c02"}) {
			t.Fatalf("run event ids = %v", finished.EventIDs)
		}
		again, err := st.FinishProcedureRun(ctx, scope, run.ID, domain.ProcedureRunFinish{Status: "succeeded"})
		if err != nil {
			t.Fatalf("second finish: %v", err)
		}
		if again.Status != "failed" {
			t.Fatalf("second finish changed status to %q", again.Status)
		}
		after, err := st.ProcedureByID(ctx, scope, p.ID)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if after.ShadowRuns != 0 {
			t.Fatalf("active procedure shadow_runs = %d, want 0", after.ShadowRuns)
		}
		runs, err := st.ProcedureRuns(ctx, scope, p.ID, 10)
		if err != nil {
			t.Fatalf("runs: %v", err)
		}
		if len(runs) != 1 {
			t.Fatalf("runs = %d, want 1", len(runs))
		}
	})

	t.Run("episodes rebuild identically", func(t *testing.T) {
		st := open(t)
		sessionID := "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c03"
		appendSession(t, ctx, st, scope, sessionID, "registry")
		started := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
		eps := []domain.EpisodeInput{
			{
				ID:        "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c11",
				AgentID:   scope.AgentID,
				SessionID: sessionID,
				Goal:      "rotate the billing key",
				Actions:   []string{"tool_call: rotate", "tool_call: restart"},
				Outcome:   "the worker restarted with the new key",
				EventIDs:  []string{"0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c21"},
				StartedAt: started,
				EndedAt:   started.Add(2 * time.Minute),
			},
			{
				ID:        "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c12",
				AgentID:   scope.AgentID,
				SessionID: sessionID,
				Goal:      "verify the invoice job",
				Actions:   []string{"tool_call: check"},
				Outcome:   "invoices run cleanly",
				EventIDs:  []string{"0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c22"},
				StartedAt: started.Add(3 * time.Minute),
				EndedAt:   started.Add(4 * time.Minute),
			},
		}
		if n, err := st.ReplaceEpisodes(ctx, scope, sessionID, eps); err != nil || n != 2 {
			t.Fatalf("replace episodes = %d, %v", n, err)
		}
		first, err := st.ListEpisodes(ctx, scope, domain.EpisodeQuery{SessionID: sessionID})
		if err != nil {
			t.Fatalf("list episodes: %v", err)
		}
		if len(first) != 2 {
			t.Fatalf("episodes = %d, want 2", len(first))
		}
		if first[0].Goal != "verify the invoice job" {
			t.Fatalf("episodes are not newest first: %+v", first)
		}
		if !equalStrings(first[1].Actions, eps[0].Actions) {
			t.Fatalf("actions round-trip = %v, want %v", first[1].Actions, eps[0].Actions)
		}

		// Rebuilding the same window must produce the same rows, not duplicates.
		if n, err := st.ReplaceEpisodes(ctx, scope, sessionID, eps); err != nil || n != 2 {
			t.Fatalf("second replace = %d, %v", n, err)
		}
		second, err := st.ListEpisodes(ctx, scope, domain.EpisodeQuery{SessionID: sessionID})
		if err != nil {
			t.Fatalf("second list: %v", err)
		}
		if len(second) != len(first) {
			t.Fatalf("second rebuild produced %d rows, want %d", len(second), len(first))
		}
		for i := range first {
			if first[i].ID != second[i].ID ||
				!first[i].StartedAt.Equal(second[i].StartedAt) ||
				!first[i].EndedAt.Equal(second[i].EndedAt) {
				t.Fatalf("row %d changed across rebuilds: %+v vs %+v", i, first[i], second[i])
			}
		}
	})

	t.Run("registry search", func(t *testing.T) {
		st := open(t)
		if _, err := st.PutSkill(ctx, scope, domain.SkillInput{
			Name:        "rotate-credential",
			Description: "Rotate a leaked credential.",
			WhenToUse:   "when a credential leaks",
			Content:     "run the rotation script",
		}); err != nil {
			t.Fatalf("put skill: %v", err)
		}
		proc, err := st.PutProcedure(ctx, scope, domain.ProcedureInput{
			Name:  "drain-and-restart",
			Goal:  "Drain a worker and restart it.",
			Steps: []string{"drain the queue", "restart the worker"},
		})
		if err != nil {
			t.Fatalf("put procedure: %v", err)
		}

		hits, err := st.SearchSkills(ctx, scope, domain.RegistryQuery{}, "leaked credential", nil)
		if err != nil {
			t.Fatalf("search skills: %v", err)
		}
		if len(hits) == 0 || hits[0].Skill.Name != "rotate-credential" || hits[0].Score <= 0 {
			t.Fatalf("skill hits = %+v", hits)
		}

		phits, err := st.SearchProcedures(ctx, scope, domain.RegistryQuery{}, "restart the worker", nil)
		if err != nil {
			t.Fatalf("search procedures: %v", err)
		}
		if len(phits) == 0 || phits[0].Procedure.ID != proc.ID {
			t.Fatalf("procedure hits = %+v", phits)
		}
	})
}

func equalStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}
