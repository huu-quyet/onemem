package postgres

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/testkit/storetest"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

func TestRegistryGroups(t *testing.T) {
	ctx := context.Background()
	st, dsn := newTestStore(t)
	db := testpg.SQL(t, dsn)
	admin, err := OpenAdmin(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)

	otherTenant := uuid.Must(uuid.NewV7()).String()
	if _, err := db.Exec(`INSERT INTO onemem.tenants (id, slug, name) VALUES ($1, 'other-co', 'Other')`, otherTenant); err != nil {
		t.Fatal(err)
	}
	addUser := func(tenant, ref string) domain.Scope {
		id := uuid.Must(uuid.NewV7()).String()
		if _, err := db.Exec(`INSERT INTO onemem.users (id, tenant_id, external_ref) VALUES ($1, $2, $3)`, id, tenant, ref); err != nil {
			t.Fatal(err)
		}
		return domain.Scope{TenantID: tenant, UserID: id, AgentID: "planner"}
	}
	member, colleague, foreign := addUser(auth.SeedTenantID, "member"), addUser(auth.SeedTenantID, "colleague"), addUser(otherTenant, "member")
	const org = "/1/ORG1"
	if err := admin.CreateGroup(ctx, "local", org, "Org 1"); err != nil {
		t.Fatal(err)
	}
	if err := admin.AddGroupMember(ctx, "local", org, "member"); err != nil {
		t.Fatal(err)
	}
	storetest.RunRegistryGroups(t, st, member, colleague, foreign)

	cold := func(s domain.Scope) int64 {
		t.Helper()
		v, err := st.CacheVersions(ctx, s)
		if err != nil {
			t.Fatal(err)
		}
		return v.Cold
	}
	sharer := member
	sharer.CanShare = true
	owned, err := st.PutSkill(ctx, sharer, domain.SkillInput{Name: "last", Owner: domain.Owner{Kind: domain.OwnerGroup, GroupRef: org},
		Description: "d", WhenToUse: "w", Content: "c"})
	if err != nil {
		t.Fatal(err)
	}
	readable := func(s domain.Scope) bool {
		t.Helper()
		_, err := st.SkillByID(ctx, s, owned.ID)
		if err != nil && !errors.Is(err, domain.ErrNotFound) {
			t.Fatal(err)
		}
		return err == nil
	}

	// Each change of membership counts at once and moves the epoch of that user.
	before, others := cold(member), cold(colleague)
	if err := admin.RemoveGroupMember(ctx, "local", org, "member"); err != nil {
		t.Fatal(err)
	}
	if readable(member) || cold(member) != before+1 || cold(colleague) != others {
		t.Errorf("after leaving: readable = %v, epoch %d -> %d, colleague %d -> %d",
			readable(member), before, cold(member), others, cold(colleague))
	}
	if err := admin.AddGroupMember(ctx, "local", org, "member"); err != nil {
		t.Fatal(err)
	}
	if !readable(member) || cold(member) != before+2 {
		t.Errorf("after joining: readable = %v, epoch %d -> %d", readable(member), before, cold(member))
	}
	if err := admin.AddGroupMember(ctx, "local", org, "member"); err != nil || cold(member) != before+2 {
		t.Errorf("joining twice = %v, epoch %d", err, cold(member))
	}
	for name, err := range map[string]error{
		"unknown group":  admin.AddGroupMember(ctx, "local", "/9", "member"),
		"unknown user":   admin.AddGroupMember(ctx, "local", org, "nobody"),
		"unknown tenant": admin.AddGroupMember(ctx, "nowhere", org, "member"),
	} {
		if err == nil || !strings.Contains(err.Error(), "not found") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := admin.CreateGroup(ctx, "local", "two words", ""); err == nil {
		t.Error("created a group whose ref has a space")
	}

	groups, err := admin.ListGroups(ctx, "local")
	if err != nil || len(groups) == 0 || groups[0].Ref != org || groups[0].Name != "Org 1" ||
		len(groups[0].Members) != 1 || groups[0].Members[0] != "member" || groups[0].Skills == 0 {
		t.Fatalf("groups = %+v, %v", groups, err)
	}

	// Deleting a group takes its rows along and leaves the same ref elsewhere.
	gone, err := admin.DeleteGroup(ctx, "local", org)
	if err != nil || gone.Skills != groups[0].Skills {
		t.Fatalf("delete = %+v, %v", gone, err)
	}
	if readable(member) || cold(member) != before+3 {
		t.Errorf("after the deletion: readable = %v, epoch %d -> %d", readable(member), before, cold(member))
	}
	var here, abroad int
	if err := db.QueryRow(`SELECT count(*) FILTER (WHERE tenant_id = $1), count(*) FILTER (WHERE tenant_id = $2)
		FROM onemem.procedures WHERE owner_group = $3`, auth.SeedTenantID, otherTenant, org).Scan(&here, &abroad); err != nil {
		t.Fatal(err)
	}
	if here != 0 || abroad == 0 {
		t.Errorf("after the deletion %d procedures remain here and %d in the other tenant", here, abroad)
	}
}
