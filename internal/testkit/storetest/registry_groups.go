package storetest

import (
	"context"
	"errors"
	"testing"

	"github.com/huu-quyet/onemem/internal/domain"
)

// RunRegistryGroups checks who can read and change a skill or procedure owned by
// a group. member is stored as a member of "/1/ORG1"; colleague belongs to no
// group of the same tenant, and foreign is a user of another tenant. Nobody may
// change shared memory unless the test says so.
func RunRegistryGroups(t *testing.T, st Store, member, colleague, foreign domain.Scope) {
	t.Helper()
	ctx := context.Background()
	const (
		text = "restart the billing worker"
		org  = "/1/ORG1"
		team = "/1/ORG1/TEAM"
	)
	active := domain.RegistryQuery{Statuses: []string{domain.RegistryActive}, AgentID: "planner", Limit: 20}

	asserting := func(s domain.Scope, refs ...string) domain.Scope {
		t.Helper()
		groups, err := domain.NewGroupRefs(refs)
		if err != nil {
			t.Fatal(err)
		}
		s.Groups = groups
		return s
	}
	sharing := func(s domain.Scope) domain.Scope {
		s.CanShare = true
		return s
	}
	ofGroup := func(ref string) domain.Owner { return domain.Owner{Kind: domain.OwnerGroup, GroupRef: ref} }
	put := func(t *testing.T, s domain.Scope, name string, owner domain.Owner) domain.Procedure {
		t.Helper()
		p, err := st.PutProcedure(ctx, sharing(s), domain.ProcedureInput{Name: name, Owner: owner, Goal: text, Steps: []string{"drain"}})
		if err != nil {
			t.Fatalf("put %s as %+v: %v", name, owner, err)
		}
		if p, err = st.PromoteProcedure(ctx, sharing(s), p.ID, domain.PromoteGate{}); err != nil {
			t.Fatalf("promote %s: %v", name, err)
		}
		return p
	}
	putSkill := func(t *testing.T, s domain.Scope, name string, owner domain.Owner) domain.Skill {
		t.Helper()
		sk, err := st.PutSkill(ctx, sharing(s), domain.SkillInput{Name: name, Owner: owner, Description: text, WhenToUse: "w", Content: "c"})
		if err != nil {
			t.Fatalf("put skill %s as %+v: %v", name, owner, err)
		}
		if sk, err = st.PromoteSkill(ctx, sharing(s), sk.ID); err != nil {
			t.Fatalf("promote skill %s: %v", name, err)
		}
		return sk
	}
	found := func(t *testing.T, s domain.Scope) map[string]bool {
		t.Helper()
		ids := map[string]bool{}
		procs, err := st.SearchProcedures(ctx, s, active, text, nil)
		if err != nil {
			t.Fatalf("search: %v", err)
		}
		for _, h := range procs {
			ids[h.Procedure.ID] = true
		}
		skills, err := st.SearchSkills(ctx, s, active, text, nil)
		if err != nil {
			t.Fatalf("search skills: %v", err)
		}
		for _, h := range skills {
			ids[h.Skill.ID] = true
		}
		return ids
	}

	proc := put(t, member, "of-group", ofGroup(org))
	skill := putSkill(t, member, "of-group", ofGroup(org))
	if proc.Owner != ofGroup(org) || skill.Owner != ofGroup(org) {
		t.Fatalf("owners = %+v and %+v", proc.Owner, skill.Owner)
	}

	t.Run("only members read", func(t *testing.T) {
		// foreign has a group with the same ref in its own tenant.
		abroad := put(t, asserting(foreign, org), "of-group", ofGroup(org))
		for name, tc := range map[string]struct {
			scope domain.Scope
			sees  bool
		}{
			"stored member":                       {member, true},
			"credential asserts the group":        {asserting(colleague, "/2", org), true},
			"no group":                            {colleague, false},
			"another group":                       {asserting(colleague, "/1/ORG2"), false},
			"a parent and a child of it":          {asserting(colleague, "/1", team), false},
			"same ref in another tenant":          {asserting(foreign, org), false},
			"same ref, another tenant, can share": {sharing(asserting(foreign, org)), false},
		} {
			hits := found(t, tc.scope)
			if hits[proc.ID] != tc.sees || hits[skill.ID] != tc.sees {
				t.Errorf("%s: search finds procedure %v and skill %v, want %v", name, hits[proc.ID], hits[skill.ID], tc.sees)
			}
			if tc.scope.TenantID != foreign.TenantID && hits[abroad.ID] {
				t.Errorf("%s: search finds the procedure of another tenant", name)
			}
			_, procErr := st.ProcedureByID(ctx, tc.scope, proc.ID)
			_, skillErr := st.SkillByID(ctx, tc.scope, skill.ID)
			for _, err := range []error{procErr, skillErr} {
				if tc.sees && err != nil || !tc.sees && !errors.Is(err, domain.ErrNotFound) {
					t.Errorf("%s: read by id = %v, sees = %v", name, err, tc.sees)
				}
			}
			procs, err := st.ListProcedures(ctx, tc.scope, domain.RegistryQuery{Name: "of-group"})
			if err != nil {
				t.Fatal(err)
			}
			listed := false
			for _, p := range procs {
				listed = listed || p.ID == proc.ID
			}
			if listed != tc.sees {
				t.Errorf("%s: listed = %v, want %v", name, listed, tc.sees)
			}
			if _, err := st.StartProcedureRun(ctx, tc.scope, domain.ProcedureRunInput{ProcedureID: proc.ID}); (err == nil) != tc.sees {
				t.Errorf("%s: run = %v, sees = %v", name, err, tc.sees)
			}
		}
	})

	t.Run("a write needs the group and CanShare", func(t *testing.T) {
		in := domain.SkillInput{Name: "w", Description: "d", WhenToUse: "w", Content: "c"}
		for name, tc := range map[string]struct {
			scope domain.Scope
			ref   string
			want  error
		}{
			"member without CanShare":   {member, org, domain.ErrShareRequired},
			"asserted without CanShare": {asserting(colleague, org), org, domain.ErrShareRequired},
			"not a member":              {sharing(colleague), org, domain.ErrGroupNotFound},
			"member of another group":   {sharing(asserting(colleague, "/1/ORG2")), org, domain.ErrGroupNotFound},
			"no such group":             {sharing(member), "/9", domain.ErrGroupNotFound},
			"asserted, not seen before": {sharing(asserting(colleague, "/1/ORG3")), "/1/ORG3", nil},
		} {
			in.Owner = ofGroup(tc.ref)
			if _, err := st.PutSkill(ctx, tc.scope, in); !errors.Is(err, tc.want) {
				t.Errorf("%s: put = %v, want %v", name, err, tc.want)
			}
		}
		if _, err := st.DeprecateSkill(ctx, member, skill.ID); !errors.Is(err, domain.ErrShareRequired) {
			t.Errorf("a member without CanShare deprecates: %v", err)
		}
		if _, err := st.DeprecateSkill(ctx, sharing(colleague), skill.ID); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("CanShare reaches a group of others: %v", err)
		}
	})

	t.Run("the narrower owner wins", func(t *testing.T) {
		wide := asserting(member, team)
		tenant := put(t, wide, "same-name", domain.Owner{Kind: domain.OwnerTenant})
		agent := put(t, wide, "same-name", domain.Owner{Kind: domain.OwnerAgent, AgentID: "planner"})
		atOrg := put(t, wide, "same-name", ofGroup(org))
		atTeam := put(t, wide, "same-name", ofGroup(team))
		if atOrg.Version != 1 || atTeam.Version != 1 {
			t.Errorf("versions = %d and %d; each group counts its own", atOrg.Version, atTeam.Version)
		}
		if p, err := st.ProcedureByID(ctx, wide, atOrg.ID); err != nil || p.Status != domain.RegistryActive {
			t.Errorf("promoting in one group changed the row of another: %q, %v", p.Status, err)
		}
		expect := func(name string, s domain.Scope, want domain.Procedure) {
			t.Helper()
			hits := found(t, s)
			for _, p := range []domain.Procedure{tenant, agent, atOrg, atTeam} {
				if hits[p.ID] != (p.ID == want.ID) {
					t.Errorf("%s: the row of %+v selected = %v", name, p.Owner, hits[p.ID])
				}
			}
		}
		expect("both groups", wide, atTeam)
		expect("the parent group only", member, atOrg)
		expect("no group", colleague, agent)
		mine := put(t, wide, "same-name", domain.Owner{})
		expect("own row", wide, mine)
		if !found(t, wide)[mine.ID] {
			t.Error("the user's own procedure does not replace the group's")
		}
		again := put(t, wide, "same-name", ofGroup(team))
		if p, err := st.ProcedureByID(ctx, wide, atTeam.ID); err != nil || again.Version != 2 || p.Status != domain.RegistryDeprecated {
			t.Errorf("version %d leaves its predecessor %q, %v", again.Version, p.Status, err)
		}
		first := putSkill(t, wide, "same-name", ofGroup(org))
		putSkill(t, wide, "same-name", ofGroup(team))
		if sk, err := st.SkillByID(ctx, wide, first.ID); err != nil || sk.Status != domain.RegistryActive {
			t.Errorf("promoting a skill in one group changed another's: %q, %v", sk.Status, err)
		}
	})

	t.Run("embedding queue", func(t *testing.T) {
		items, err := st.PendingRegistryEmbeddings(ctx, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range items {
			if it.ID != skill.ID {
				continue
			}
			system := domain.Scope{TenantID: it.TenantID, UserID: it.UserID}
			if _, err := st.SkillByID(ctx, system, it.ID); err != nil {
				t.Errorf("the worker cannot read a group's skill: %v", err)
			}
			vec := make([]float32, 1024)
			vec[0] = 1
			if err := st.SetSkillEmbedding(ctx, system, it.ID, "m", vec); err != nil {
				t.Errorf("the worker cannot embed a group's skill: %v", err)
			}
			if hits, err := st.SearchSkills(ctx, colleague, active, text, vec); err != nil {
				t.Error(err)
			} else {
				for _, h := range hits {
					if h.Skill.ID == skill.ID {
						t.Error("a vector search gives a group's skill to somebody else")
					}
				}
			}
			return
		}
		t.Error("a group's skill is not queued for embedding")
	})
}
