package postgres_test

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// TestCheckServingRoleRefusesOwner keeps the owner dsn from becoming a serving
// credential: SUPERUSER or BYPASSRLS would make every tenant filter optional.
func TestCheckServingRoleRefusesOwner(t *testing.T) {
	dsn := testpg.DSN(t)
	ctx := context.Background()
	st, err := postgres.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()

	err = postgres.CheckServingRole(ctx, st)
	if err == nil {
		t.Fatal("owner dsn accepted as a serving role")
	}
	if !strings.Contains(err.Error(), "owner dsn") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestCheckServingRoleAcceptsLogin proves a dedicated login that only holds
// onemem_app and onemem_readonly is a valid serving identity.
func TestCheckServingRoleAcceptsLogin(t *testing.T) {
	dsn := testpg.DSN(t)
	ctx := context.Background()

	const role, password = "onemem_it_login", "onemem_it_login_pw"
	dropRole(t, dsn, role)
	execAdmin(t, dsn, "CREATE ROLE "+role+" LOGIN PASSWORD '"+password+"' NOSUPERUSER NOBYPASSRLS NOINHERIT")
	execAdmin(t, dsn, "GRANT onemem_app, onemem_readonly TO "+role)
	t.Cleanup(func() { dropRole(t, dsn, role) })

	st, err := postgres.Open(ctx, dsnForUser(t, dsn, role, password))
	if err != nil {
		t.Fatalf("open as %s: %v", role, err)
	}
	defer st.Close()
	if err := postgres.CheckServingRole(ctx, st); err != nil {
		t.Fatalf("login rejected: %v", err)
	}
}

func execAdmin(t *testing.T, dsn, statement string) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, statement); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func dropRole(t *testing.T, dsn, role string) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer conn.Close(ctx)
	for _, statement := range []string{
		"REVOKE onemem_app, onemem_readonly FROM " + role,
		"DROP OWNED BY " + role,
		"DROP ROLE IF EXISTS " + role,
	} {
		_, _ = conn.Exec(ctx, statement)
	}
}

func dsnForUser(t *testing.T, dsn, user, password string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	u.User = url.UserPassword(user, password)
	return u.String()
}
