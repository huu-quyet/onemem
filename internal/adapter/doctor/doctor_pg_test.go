package doctor_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/adapter/doctor"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

func TestPostgresHealthy(t *testing.T) {
	dsn := testpg.DSN(t)
	ctx := context.Background()
	// A healthy deployment serves through a dedicated NOINHERIT login, never
	// the owner DSN; doctor fails the owner case (see doctor_roles_pg_test.go).
	cfg := config.Config{
		AuthMode:    config.ModeHubManaged,
		DBURL:       servingLogin(t, dsn),
		DataDir:     t.TempDir(),
		CacheDir:    "",
		CacheDriver: "auto",
		PolicyFile:  writePolicyFile(t),
	}
	rep := doctor.Run(ctx, cfg)
	for _, name := range []string{"db", "login-role", "definer-grants", "schema", "rls", "role", "vector", "epochs", "identity",
		"clock", "fts", "tenant-policy", "policy-file", "storage"} {
		if !hasCheck(rep, name, doctor.StatusOK) {
			t.Errorf("check %q not ok: %+v", name, rep.Checks)
		}
	}
	if rep.ExitCode() != 0 {
		t.Fatalf("exit code = %d, want 0: %+v", rep.ExitCode(), rep.Checks)
	}
}

// A stored policy that does not parse (or whose recorded hash is stale) makes
// the server silently fall back to defaults, so doctor must fail loudly.
func TestPostgresFlagsUnusableTenantPolicy(t *testing.T) {
	dsn := testpg.DSN(t)
	ctx := context.Background()
	admin, err := postgres.OpenAdmin(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)

	slug := "doc-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
	if _, err := admin.CreateTenant(ctx, slug, "Doctor"); err != nil {
		t.Fatal(err)
	}
	good, err := json.Marshal(policy.Default())
	if err != nil {
		t.Fatal(err)
	}
	goodVersion, err := policy.Version(policy.Default())
	if err != nil {
		t.Fatal(err)
	}
	// Leave the shared database healthy for the other tests in this package.
	t.Cleanup(func() { _, _ = admin.ApplyTenantPolicy(ctx, slug, good, goodVersion, "test-cleanup") })

	cfg := config.Config{AuthMode: config.ModeHubManaged, DBURL: dsn, DataDir: t.TempDir(), CacheDriver: "auto",
		PolicyFile: writePolicyFile(t)}

	if _, err := admin.ApplyTenantPolicy(ctx, slug, []byte(`{"schema_version":1,"bogus":true}`), "feedfacefeed", "test"); err != nil {
		t.Fatal(err)
	}
	if rep := doctor.Run(ctx, cfg); !hasCheck(rep, "tenant-policy", doctor.StatusFail) {
		t.Fatalf("invalid stored policy not flagged: %+v", rep.Checks)
	}

	if _, err := admin.ApplyTenantPolicy(ctx, slug, good, "feedfacefeed", "test"); err != nil {
		t.Fatal(err)
	}
	if rep := doctor.Run(ctx, cfg); !hasCheck(rep, "tenant-policy", doctor.StatusFail) {
		t.Fatalf("stale recorded hash not flagged: %+v", rep.Checks)
	}

	if _, err := admin.ApplyTenantPolicy(ctx, slug, good, goodVersion, "test"); err != nil {
		t.Fatal(err)
	}
	if rep := doctor.Run(ctx, cfg); !hasCheck(rep, "tenant-policy", doctor.StatusOK) {
		t.Fatalf("valid stored policy flagged: %+v", rep.Checks)
	}
}

// Tenants without a stored policy are only a warning when nothing else supplies
// one: they would silently run on the built-in defaults.
func TestPostgresWarnsWhenTenantsRunOnBuiltInDefaults(t *testing.T) {
	dsn := testpg.DSN(t)
	ctx := context.Background()
	admin, err := postgres.OpenAdmin(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	if _, err := admin.CreateTenant(ctx, "nopol-"+strings.ReplaceAll(uuid.NewString(), "-", "")[:8], "No policy"); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{AuthMode: config.ModeHubManaged, DBURL: dsn, DataDir: t.TempDir(), CacheDriver: "auto"}
	if rep := doctor.Run(ctx, cfg); !hasCheck(rep, "tenant-policy", doctor.StatusWarn) {
		t.Fatalf("tenant without policy and no --policy file must warn: %+v", rep.Checks)
	}
}

func writePolicyFile(t *testing.T) string {
	t.Helper()
	raw, err := json.Marshal(policy.Default())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "onemem.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
