package postgres

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/testkit/storetest"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

func TestRegistryOwners(t *testing.T) {
	ctx := context.Background()
	dsn := testpg.DSN(t)
	db := testpg.SQL(t, dsn)
	st, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	addUser := func(tenant string) domain.Scope {
		id := uuid.Must(uuid.NewV7()).String()
		if _, err := db.Exec(`INSERT INTO onemem.users (id, tenant_id, external_ref) VALUES ($1, $2, $3)`, id, tenant, id); err != nil {
			t.Fatal(err)
		}
		return domain.Scope{TenantID: tenant, UserID: id, AgentID: "planner"}
	}
	otherTenant := uuid.Must(uuid.NewV7()).String()
	if _, err := db.Exec(`INSERT INTO onemem.tenants (id, slug, name) VALUES ($1, 'other-co', 'Other')`, otherTenant); err != nil {
		t.Fatal(err)
	}
	author, colleague := addUser(auth.SeedTenantID), addUser(auth.SeedTenantID)
	storetest.RunRegistryOwners(t, st, author, colleague, addUser(otherTenant))

	// Deleting the author removes what they owned and keeps what they shared.
	if _, err := db.Exec(`DELETE FROM onemem.users WHERE id = $1`, author.UserID); err != nil {
		t.Fatal(err)
	}
	var own, shared, authored int
	if err := db.QueryRow(`SELECT count(*) FILTER (WHERE name = 'private'), count(*) FILTER (WHERE name = 'of-tenant'), count(created_by)
		FROM onemem.procedures`).Scan(&own, &shared, &authored); err != nil {
		t.Fatal(err)
	}
	if own != 0 || shared != 1 || authored != 0 {
		t.Errorf("after deleting the author: own=%d shared=%d authored=%d; want 0, 1, 0", own, shared, authored)
	}
}
