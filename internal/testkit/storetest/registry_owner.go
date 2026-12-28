package storetest

import (
	"context"
	"errors"
	"testing"

	"github.com/huu-quyet/onemem/internal/domain"
)

// RunRegistryOwners checks who can read and change a skill or procedure owned by
// a user, an agent or the tenant. other is a second user of scope's tenant and
// foreign a user of another tenant.
func RunRegistryOwners(t *testing.T, st Store, scope, other, foreign domain.Scope) {
	t.Helper()
	ctx := context.Background()
	const text = "restart the billing worker"

	curator := scope
	curator.CanShare = true
	active := domain.RegistryQuery{Statuses: []string{domain.RegistryActive}, AgentID: "planner", Limit: 5}

	put := func(t *testing.T, s domain.Scope, name string, owner domain.Owner) domain.Procedure {
		t.Helper()
		p, err := st.PutProcedure(ctx, s, domain.ProcedureInput{Name: name, Owner: owner, Goal: text, Steps: []string{"drain", "restart"}})
		if err != nil {
			t.Fatalf("put %s as %+v: %v", name, owner, err)
		}
		if p, err = st.PromoteProcedure(ctx, s, p.ID, domain.PromoteGate{}); err != nil {
			t.Fatalf("promote %s: %v", name, err)
		}
		return p
	}
	found := func(t *testing.T, s domain.Scope, q domain.RegistryQuery) map[string]bool {
		t.Helper()
		hits, err := st.SearchProcedures(ctx, s, q, text, nil)
		if err != nil {
			t.Fatalf("search: %v", err)
		}
		ids := map[string]bool{}
		for _, h := range hits {
			ids[h.Procedure.ID] = true
		}
		return ids
	}

	private := put(t, scope, "private", domain.Owner{})
	agents := put(t, curator, "of-agent", domain.Owner{Kind: domain.OwnerAgent, AgentID: "planner"})
	tenants := put(t, curator, "of-tenant", domain.Owner{Kind: domain.OwnerTenant})

	t.Run("search", func(t *testing.T) {
		otherAgent := active
		otherAgent.AgentID = "ioc"
		noAgent := active
		noAgent.AgentID = ""
		for name, tc := range map[string]struct {
			scope domain.Scope
			query domain.RegistryQuery
			want  []string
		}{
			"owner":                {scope, active, []string{private.ID, agents.ID, tenants.ID}},
			"colleague":            {other, active, []string{agents.ID, tenants.ID}},
			"colleague's agent":    {other, otherAgent, []string{tenants.ID}},
			"caller without agent": {other, noAgent, []string{tenants.ID}},
			"another tenant":       {foreign, active, nil},
		} {
			got := found(t, tc.scope, tc.query)
			if len(got) != len(tc.want) {
				t.Errorf("%s sees %d procedures, want %d", name, len(got), len(tc.want))
			}
			for _, id := range tc.want {
				if !got[id] {
					t.Errorf("%s does not see %s", name, id)
				}
			}
		}
	})

	t.Run("read by id", func(t *testing.T) {
		if _, err := st.ProcedureByID(ctx, other, private.ID); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("a colleague reads a private procedure: %v", err)
		}
		if got, err := st.ProcedureByID(ctx, other, agents.ID); err != nil || got.Owner != agents.Owner {
			t.Errorf("a colleague reads a shared procedure as %+v, %v", got.Owner, err)
		}
		if _, err := st.ProcedureByID(ctx, foreign, tenants.ID); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("another tenant reads a shared procedure: %v", err)
		}
	})

	t.Run("changing shared memory needs CanShare", func(t *testing.T) {
		_, err := st.PutSkill(ctx, other, domain.SkillInput{
			Name: "x", Owner: domain.Owner{Kind: domain.OwnerTenant}, Description: "d", WhenToUse: "w", Content: "c",
		})
		if !errors.Is(err, domain.ErrShareRequired) {
			t.Errorf("put = %v, want share_required", err)
		}
		if _, err := st.DeprecateProcedure(ctx, other, tenants.ID); !errors.Is(err, domain.ErrShareRequired) {
			t.Errorf("deprecate = %v, want share_required", err)
		}
		sharer := other
		sharer.CanShare = true
		if _, err := st.DeprecateProcedure(ctx, sharer, private.ID); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("CanShare reaches another user's own procedure: %v", err)
		}
		foreign := foreign
		foreign.CanShare = true
		if _, err := st.DeprecateProcedure(ctx, foreign, tenants.ID); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("CanShare reaches another tenant: %v", err)
		}
	})

	t.Run("the narrower owner wins", func(t *testing.T) {
		wide := put(t, curator, "same-name", domain.Owner{Kind: domain.OwnerTenant})
		mid := put(t, curator, "same-name", domain.Owner{Kind: domain.OwnerAgent, AgentID: "planner"})
		if wide.Version != 1 || mid.Version != 1 {
			t.Errorf("versions = %d and %d; each owner counts its own", wide.Version, mid.Version)
		}
		if got := found(t, scope, active); got[wide.ID] || !got[mid.ID] {
			t.Errorf("tenant row selected = %v, agent row selected = %v; want only the agent's", got[wide.ID], got[mid.ID])
		}
		mine := put(t, scope, "same-name", domain.Owner{})
		if got := found(t, scope, active); got[wide.ID] || got[mid.ID] || !got[mine.ID] {
			t.Error("the user's own procedure does not replace the shared ones")
		}
		if got := found(t, other, active); !got[mid.ID] || got[mine.ID] {
			t.Error("one user's procedure changed what a colleague is given")
		}
		if still, err := st.ProcedureByID(ctx, scope, wide.ID); err != nil || still.Status != domain.RegistryActive {
			t.Errorf("promoting a narrower row changed the tenant's: %q, %v", still.Status, err)
		}
	})

	t.Run("runs of a shared procedure", func(t *testing.T) {
		p, err := st.PutProcedure(ctx, curator, domain.ProcedureInput{
			Name: "measured", Owner: domain.Owner{Kind: domain.OwnerTenant}, Goal: "g", Steps: []string{"s"}, Status: domain.RegistryShadow,
		})
		if err != nil {
			t.Fatal(err)
		}
		run, err := st.StartProcedureRun(ctx, other, domain.ProcedureRunInput{ProcedureID: p.ID})
		if err != nil {
			t.Fatalf("a colleague cannot run a shared procedure: %v", err)
		}
		if _, err := st.FinishProcedureRun(ctx, other, run.ID, domain.ProcedureRunFinish{Status: "succeeded"}); err != nil {
			t.Fatal(err)
		}
		if p, err = st.ProcedureByID(ctx, scope, p.ID); err != nil || p.ShadowRuns != 1 {
			t.Errorf("shadow runs = %d, %v; want 1", p.ShadowRuns, err)
		}
		if runs, err := st.ProcedureRuns(ctx, scope, p.ID, 10); err != nil || len(runs) != 0 {
			t.Errorf("%d of a colleague's runs are listed, %v", len(runs), err)
		}
	})

	t.Run("embedding queue", func(t *testing.T) {
		items, err := st.PendingRegistryEmbeddings(ctx, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range items {
			if it.ID != tenants.ID {
				continue
			}
			system := domain.Scope{TenantID: it.TenantID, UserID: it.UserID}
			if it.UserID != "" {
				t.Errorf("shared work item names user %s", it.UserID)
			}
			if _, err := st.ProcedureByID(ctx, system, it.ID); err != nil {
				t.Errorf("the worker cannot read a shared procedure: %v", err)
			}
			return
		}
		t.Error("a shared procedure is not queued for embedding")
	})
}
