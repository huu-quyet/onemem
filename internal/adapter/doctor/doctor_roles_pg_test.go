package doctor_test

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/adapter/doctor"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

const jitSignature = "onemem.jit_provision(text, text, text, uuid, uuid, text, text)"

// migratedDSN returns a migrated database, or skips without a test server.
func migratedDSN(t *testing.T) string {
	t.Helper()
	dsn := testpg.DSN(t)
	return dsn
}

func ownerExec(t *testing.T, dsn string, statements ...string) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer conn.Close(ctx)
	for _, s := range statements {
		if _, err := conn.Exec(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

// createLogin makes a fresh login role and returns its DSN. grants are role
// names it becomes a member of.
func createLogin(t *testing.T, dsn, role, attrs string, grants ...string) string {
	t.Helper()
	const password = "doctor_it_pw"
	dropLogin(t, dsn, role)
	if !strings.Contains(attrs, "BYPASSRLS") {
		attrs += " NOBYPASSRLS"
	}
	ownerExec(t, dsn, "CREATE ROLE "+role+" LOGIN PASSWORD '"+password+"' NOSUPERUSER "+attrs)
	for _, g := range grants {
		ownerExec(t, dsn, "GRANT "+g+" TO "+role)
	}
	t.Cleanup(func() { dropLogin(t, dsn, role) })
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	u.User = url.UserPassword(role, password)
	return u.String()
}

func dropLogin(t *testing.T, dsn, role string) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer conn.Close(ctx)
	_, _ = conn.Exec(ctx, "DROP OWNED BY "+role)
	_, _ = conn.Exec(ctx, "DROP ROLE IF EXISTS "+role)
}

// servingLogin is the documented serving identity: NOINHERIT, member of
// onemem_app and onemem_readonly only.
func servingLogin(t *testing.T, dsn string) string {
	t.Helper()
	return createLogin(t, dsn, "onemem_doctor_login", "NOINHERIT", "onemem_app", "onemem_readonly")
}

func pgConfig(t *testing.T, dbURL string) config.Config {
	return config.Config{
		AuthMode:    config.ModeHubManaged,
		DBURL:       dbURL,
		DataDir:     t.TempDir(),
		CacheDriver: "auto",
		PolicyFile:  writePolicyFile(t),
	}
}

func checkDetail(rep doctor.Report, name string) string {
	for _, c := range rep.Checks {
		if c.Name == name {
			return string(c.Status) + ": " + c.Detail
		}
	}
	return "missing"
}

// TestDoctorFailsWhenServingDSNIsOwner holds the criterion that doctor FAILs
// (exit 2) when the serving session user is a superuser, has BYPASSRLS, or
// owns the tables.
func TestDoctorFailsWhenServingDSNIsOwner(t *testing.T) {
	dsn := migratedDSN(t)
	ctx := context.Background()

	cases := map[string]string{
		"superuser": dsn,
		"bypassrls": createLogin(t, dsn, "onemem_doctor_bypass", "NOINHERIT BYPASSRLS", "onemem_app"),
		// Membership in the owning role is ownership one SET ROLE away.
		"table owner": createLogin(t, dsn, "onemem_doctor_owner", "NOINHERIT", "onemem_app", ownerRole(t, dsn)),
	}
	for name, dbURL := range cases {
		t.Run(name, func(t *testing.T) {
			rep := doctor.Run(ctx, pgConfig(t, dbURL))
			if !hasCheck(rep, "login-role", doctor.StatusFail) {
				t.Fatalf("login-role = %s, want fail", checkDetail(rep, "login-role"))
			}
			if rep.ExitCode() != 2 {
				t.Fatalf("exit code = %d, want 2", rep.ExitCode())
			}
		})
	}
}

// ownerRole returns the role that owns the onemem tables.
func ownerRole(t *testing.T, dsn string) string {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var owner string
	if err := conn.QueryRow(ctx, `SELECT pg_get_userbyid(relowner) FROM pg_class WHERE oid = 'onemem.events'::regclass`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	return owner
}

func TestDoctorAcceptsDedicatedServingLogin(t *testing.T) {
	dsn := migratedDSN(t)
	rep := doctor.Run(context.Background(), pgConfig(t, servingLogin(t, dsn)))
	if !hasCheck(rep, "login-role", doctor.StatusOK) {
		t.Fatalf("login-role = %s", checkDetail(rep, "login-role"))
	}
	if !hasCheck(rep, "schema", doctor.StatusOK) {
		t.Fatalf("probes did not run as onemem_readonly: schema = %s", checkDetail(rep, "schema"))
	}
}

// TestDoctorReadonlyDSN covers ONEMEM_READONLY_DB_URL: a real read-only login
// passes and carries the probes; an owner or a writer fails.
func TestDoctorReadonlyDSN(t *testing.T) {
	dsn := migratedDSN(t)
	ctx := context.Background()
	serving := servingLogin(t, dsn)

	ro := createLogin(t, dsn, "onemem_doctor_ro", "INHERIT", "onemem_readonly")
	rep := doctor.RunWithOptions(ctx, pgConfig(t, serving), doctor.Options{ReadonlyDBURL: ro})
	for _, name := range []string{"login-role", "readonly-role", "schema", "definer-grants"} {
		if !hasCheck(rep, name, doctor.StatusOK) {
			t.Fatalf("%s = %s", name, checkDetail(rep, name))
		}
	}

	rep = doctor.RunWithOptions(ctx, pgConfig(t, serving), doctor.Options{ReadonlyDBURL: dsn})
	if !hasCheck(rep, "readonly-role", doctor.StatusFail) {
		t.Fatalf("owner accepted as readonly: %s", checkDetail(rep, "readonly-role"))
	}

	writer := createLogin(t, dsn, "onemem_doctor_rw", "INHERIT", "onemem_readonly", "onemem_app")
	rep = doctor.RunWithOptions(ctx, pgConfig(t, serving), doctor.Options{ReadonlyDBURL: writer})
	if !hasCheck(rep, "readonly-role", doctor.StatusFail) {
		t.Fatalf("onemem_app member accepted as readonly: %s", checkDetail(rep, "readonly-role"))
	}
}

// TestReadonlyRoleCannotProvisionIdentities proves the migration removed the
// write path: onemem_readonly (directly or through PUBLIC) cannot execute
// jit_provision, a read-only login cannot call it, and doctor flags a regrant.
func TestReadonlyRoleCannotProvisionIdentities(t *testing.T) {
	dsn := migratedDSN(t)
	ctx := context.Background()

	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var canExec, appCanExec bool
	if err := conn.QueryRow(ctx,
		`SELECT has_function_privilege('onemem_readonly', $1, 'EXECUTE'),
		        has_function_privilege('onemem_app', $1, 'EXECUTE')`, jitSignature).Scan(&canExec, &appCanExec); err != nil {
		t.Fatal(err)
	}
	if canExec {
		t.Fatal("onemem_readonly can execute jit_provision")
	}
	if !appCanExec {
		t.Fatal("onemem_app lost EXECUTE on jit_provision")
	}

	ro := createLogin(t, dsn, "onemem_doctor_ro_call", "INHERIT", "onemem_readonly")
	roConn, err := pgx.Connect(ctx, ro)
	if err != nil {
		t.Fatal(err)
	}
	defer roConn.Close(ctx)
	_, err = roConn.Exec(ctx, `SELECT * FROM onemem.jit_provision('https://x.test','t','s',
		'0193c000-0000-7000-8000-000000000001','0193c000-0000-7000-8000-000000000002','doctor-ro','x')`)
	if err == nil {
		t.Fatal("read-only login provisioned an identity")
	}

	rep := doctor.Run(ctx, pgConfig(t, servingLogin(t, dsn)))
	if !hasCheck(rep, "definer-grants", doctor.StatusOK) {
		t.Fatalf("definer-grants = %s", checkDetail(rep, "definer-grants"))
	}
	ownerExec(t, dsn, "GRANT EXECUTE ON FUNCTION "+jitSignature+" TO onemem_readonly")
	t.Cleanup(func() { ownerExec(t, dsn, "REVOKE ALL ON FUNCTION "+jitSignature+" FROM onemem_readonly") })
	rep = doctor.Run(ctx, pgConfig(t, servingLogin(t, dsn)))
	if !hasCheck(rep, "definer-grants", doctor.StatusFail) {
		t.Fatalf("regranted jit_provision not flagged: %s", checkDetail(rep, "definer-grants"))
	}
}
