package doctor_test

import (
	"context"
	"strings"
	"testing"

	"github.com/huu-quyet/onemem/internal/adapter/doctor"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

func migratedConfig(t *testing.T) config.Config {
	t.Helper()
	return config.Config{
		AuthMode:    config.ModeEmbedded,
		DBURL:       testpg.DSN(t),
		TenantSlug:  "local",
		DataDir:     t.TempDir(),
		CacheDriver: "auto",
	}
}

func TestDoctorHealthy(t *testing.T) {
	cfg := migratedConfig(t)
	cfg.DBURL = servingLogin(t, cfg.DBURL)
	rep := doctor.Run(context.Background(), cfg)
	if code := rep.ExitCode(); code != 0 {
		t.Fatalf("exit code = %d, want 0; checks: %+v", code, rep.Checks)
	}
	if rep.Status != doctor.StatusOK {
		t.Fatalf("status = %q", rep.Status)
	}
}

func TestDoctorReportsEveryOperationsCheck(t *testing.T) {
	cfg := migratedConfig(t)
	cfg.DBURL = servingLogin(t, cfg.DBURL)
	rep := doctor.Run(context.Background(), cfg)
	for _, name := range []string{"db", "schema", "fts", "epochs", "fk-session", "branch", "cache", "disk", "clock", "policy-file", "storage"} {
		if !hasCheck(rep, name, doctor.StatusOK) {
			t.Errorf("check %q not ok: %+v", name, rep.Checks)
		}
	}
}

func TestDoctorBranchCheckFailsWithoutConstraint(t *testing.T) {
	cfg := migratedConfig(t)
	db := testpg.SQL(t, cfg.DBURL)
	if _, err := db.Exec(`DO $body$
		DECLARE c name;
		BEGIN
			FOR c IN SELECT conname FROM pg_constraint
			          WHERE conrelid = 'onemem.events'::regclass AND contype = 'c'
			            AND pg_get_constraintdef(oid) ILIKE '%branch_id%'
			LOOP
				EXECUTE format('ALTER TABLE onemem.events DROP CONSTRAINT %I', c);
			END LOOP;
		END $body$`); err != nil {
		t.Fatal(err)
	}
	if rep := doctor.Run(context.Background(), cfg); !hasCheck(rep, "branch", doctor.StatusFail) {
		t.Fatalf("branch check should fail: %+v", rep.Checks)
	}
}

func TestDoctorUnreachableDatabase(t *testing.T) {
	cfg := config.Config{AuthMode: config.ModeEmbedded, DBURL: "postgres://nobody@127.0.0.1:1/none?connect_timeout=2", DataDir: t.TempDir(), CacheDriver: "auto"}
	rep := doctor.Run(context.Background(), cfg)
	if rep.ExitCode() != 2 {
		t.Fatalf("exit code = %d, want 2", rep.ExitCode())
	}
	if !hasCheck(rep, "db", doctor.StatusFail) {
		t.Fatalf("db check not failing: %+v", rep.Checks)
	}
}

func TestDoctorSchemaMismatch(t *testing.T) {
	cfg := migratedConfig(t)
	db := testpg.SQL(t, cfg.DBURL)
	if _, err := db.Exec(`DELETE FROM schema_migrations WHERE version = (SELECT max(version) FROM schema_migrations)`); err != nil {
		t.Fatal(err)
	}
	rep := doctor.Run(context.Background(), cfg)
	if rep.ExitCode() == 0 {
		t.Fatalf("expected failure, got ok")
	}
	if !hasCheck(rep, "schema", doctor.StatusFail) {
		t.Fatalf("schema check not failing: %+v", rep.Checks)
	}
}

func TestDoctorVersionGap(t *testing.T) {
	cfg := migratedConfig(t)
	db := testpg.SQL(t, cfg.DBURL)
	// Keep max(version) equal to the latest while an earlier version is gone, so
	// only a contiguous check can catch the gap.
	if _, err := db.Exec(`UPDATE schema_migrations SET version = version + 1`); err != nil {
		t.Fatal(err)
	}
	rep := doctor.Run(context.Background(), cfg)
	if rep.ExitCode() == 0 {
		t.Fatalf("expected failure, got ok")
	}
	if !hasCheck(rep, "schema", doctor.StatusFail) {
		t.Fatalf("schema check not failing: %+v", rep.Checks)
	}
}

func TestRedisDriverRejected(t *testing.T) {
	cfg := migratedConfig(t)
	cfg.CacheDriver = "redis"
	rep := doctor.Run(context.Background(), cfg)
	if !hasCheck(rep, "cache", doctor.StatusFail) {
		t.Fatalf("cache check should fail for redis: %+v", rep.Checks)
	}
}

func TestJSONReport(t *testing.T) {
	cfg := migratedConfig(t)
	b, err := doctor.Run(context.Background(), cfg).JSON()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"checks"`) || !strings.Contains(string(b), `"status"`) {
		t.Fatalf("unexpected json: %s", b)
	}
}

func hasCheck(rep doctor.Report, name string, st doctor.Status) bool {
	for _, c := range rep.Checks {
		if c.Name == name && c.Status == st {
			return true
		}
	}
	return false
}
