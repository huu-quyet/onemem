// Package testpg gives each test its own migrated PostgreSQL database.
//
// The schema is applied once into a template database whose name carries the
// hash of the migrations, and every test clones that template. Tests are
// therefore isolated from each other and packages can run in parallel.
//
// The admin DSN comes from ONEMEM_TEST_PG_DSN. Without it tests skip, except in
// CI (CI=true), where a missing database is a failure: a green run that silently
// skipped the storage tests would prove nothing.
package testpg

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	_ "github.com/jackc/pgx/v5/stdlib" // database/sql driver used by SQL

	"github.com/huu-quyet/onemem/internal/adapter/postgres/migrate"
)

// EnvDSN names the variable holding an admin DSN that may create databases.
const EnvDSN = "ONEMEM_TEST_PG_DSN"

var template struct {
	once sync.Once
	name string
	err  error
}

// AdminDSN returns the admin DSN, or skips (fails in CI) when there is none.
func AdminDSN(t testing.TB) string {
	t.Helper()
	dsn := os.Getenv(EnvDSN)
	if dsn == "" {
		if os.Getenv("CI") != "" {
			t.Fatalf("%s is not set: storage tests must not be skipped in CI", EnvDSN)
		}
		t.Skipf("%s not set", EnvDSN)
	}
	return dsn
}

// DSN returns an owner DSN for a new database with every migration applied.
// The database is dropped when the test ends.
func DSN(t testing.TB) string {
	t.Helper()
	admin := AdminDSN(t)
	template.once.Do(func() { template.name, template.err = ensureTemplate(admin) })
	if template.err != nil {
		t.Fatalf("prepare template database: %v", template.err)
	}
	return create(t, admin, template.name)
}

// EmptyDSN returns an owner DSN for a new database without any migration.
func EmptyDSN(t testing.TB) string {
	t.Helper()
	return create(t, AdminDSN(t), "template0")
}

// OwnerDSN returns the DSN of a login without special rights that owns a new, empty
// database, as on a managed PostgreSQL service. An administrator prepared the
// roles and the extension.
func OwnerDSN(t testing.TB) string {
	t.Helper()
	admin := AdminDSN(t)
	template.once.Do(func() { template.name, template.err = ensureTemplate(admin) }) // creates the shared roles
	if template.err != nil {
		t.Fatalf("prepare template database: %v", template.err)
	}
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatal(err)
	}
	login := "owner_" + hex.EncodeToString(raw[:])
	run := func(dsn string, statements ...string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		conn, err := pgx.Connect(ctx, dsn)
		if err != nil {
			return err
		}
		defer conn.Close(ctx)
		for _, s := range statements {
			if _, err := conn.Exec(ctx, s); err != nil {
				return fmt.Errorf("%s: %w", s, err)
			}
		}
		return nil
	}
	// Registered before the database, so it runs after the database is gone.
	t.Cleanup(func() {
		if err := run(admin, "DROP ROLE IF EXISTS "+login); err != nil {
			t.Logf("drop role: %v", err)
		}
	})
	if err := run(admin,
		"CREATE ROLE "+login+" LOGIN PASSWORD '"+login+"' NOSUPERUSER NOBYPASSRLS NOCREATEROLE NOCREATEDB",
		"GRANT onemem_owner TO "+login+" WITH INHERIT TRUE",
		"GRANT onemem_app TO "+login+" WITH INHERIT FALSE, SET TRUE"); err != nil {
		t.Fatal(err)
	}
	dsn := create(t, admin, "template0")
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := run(dsn, "CREATE EXTENSION vector",
		"ALTER DATABASE "+strings.TrimPrefix(u.Path, "/")+" OWNER TO "+login); err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(login, login)
	return u.String()
}

// Clone returns the DSN of a copy of the database behind dsn, for the same login.
func Clone(t testing.TB, dsn string) string {
	t.Helper()
	from, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	to, err := url.Parse(create(t, AdminDSN(t), strings.TrimPrefix(from.Path, "/")))
	if err != nil {
		t.Fatal(err)
	}
	to.User = from.User
	return to.String()
}

// SQL opens an owner connection whose search_path is the application schema.
// The test owner is a superuser, so it bypasses row level security: use it to
// seed and inspect rows, never to prove isolation.
func SQL(t testing.TB, dsn string) *sql.DB {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	q := u.Query()
	q.Set("search_path", "onemem,public")
	u.RawQuery = q.Encode()
	db, err := sql.Open("pgx", u.String())
	if err != nil {
		t.Fatalf("open postgres: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func create(t testing.TB, admin, from string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatalf("connect test postgres: %v", err)
	}
	defer conn.Close(ctx)
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatal(err)
	}
	name := "t_" + hex.EncodeToString(raw[:])
	if _, err := conn.Exec(ctx, fmt.Sprintf("CREATE DATABASE %s TEMPLATE %s", name, from)); err != nil {
		t.Fatalf("create test database: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		conn, err := pgx.Connect(ctx, admin)
		if err != nil {
			t.Logf("drop %s: %v", name, err)
			return
		}
		defer conn.Close(ctx)
		if _, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
			t.Logf("drop %s: %v", name, err)
		}
	})
	dsn, err := withDatabase(admin, name)
	if err != nil {
		t.Fatal(err)
	}
	return dsn
}

// ensureTemplate builds the template for this set of migrations unless another
// test process already did. It is built under a temporary name and renamed when
// complete, so an interrupted run never leaves a half-migrated template behind.
func ensureTemplate(admin string) (string, error) {
	files, err := migrate.Files()
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for _, f := range files {
		h.Write([]byte(f.Checksum))
	}
	name := "tpl_" + hex.EncodeToString(h.Sum(nil)[:8])

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		return "", err
	}
	defer conn.Close(ctx)
	// Session lock: released when the connection closes.
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock(hashtext('testpg:template'))"); err != nil {
		return "", err
	}
	var exists bool
	if err := conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)", name).Scan(&exists); err != nil {
		return "", err
	}
	if exists {
		return name, nil
	}
	building := name + "_building"
	if _, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+building+" WITH (FORCE)"); err != nil {
		return "", err
	}
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+building+" TEMPLATE template0"); err != nil {
		return "", err
	}
	dsn, err := withDatabase(admin, building)
	if err != nil {
		return "", err
	}
	if _, err := migrate.RunPostgres(ctx, dsn); err != nil {
		return "", err
	}
	if _, err := conn.Exec(ctx, fmt.Sprintf("ALTER DATABASE %s RENAME TO %s", building, name)); err != nil {
		return "", err
	}
	return name, nil
}

func withDatabase(dsn, name string) (string, error) {
	u, err := url.Parse(dsn)
	if err != nil {
		return "", fmt.Errorf("parse dsn: %w", err)
	}
	u.Path = "/" + name
	return u.String(), nil
}
