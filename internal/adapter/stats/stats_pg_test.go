package stats_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/adapter/stats"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

func TestPostgresRequiresKnownTenantAndReadsItUnderRLS(t *testing.T) {
	dsn := testpg.DSN(t)
	ctx := context.Background()
	admin, err := postgres.OpenAdmin(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	slug := "stats-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
	if _, err := admin.CreateTenant(ctx, slug, "Stats"); err != nil {
		t.Fatal(err)
	}

	if _, err := stats.Postgres(ctx, dsn, ""); err == nil {
		t.Fatal("PostgreSQL stats without --tenant must fail")
	}
	if _, err := stats.Postgres(ctx, dsn, "missing-"+slug); err == nil {
		t.Fatal("unknown tenant must fail")
	}
	s, err := stats.Postgres(ctx, dsn, slug)
	if err != nil {
		t.Fatal(err)
	}
	if s.Tenant != slug || s.Events != 0 || s.Sessions != 0 || s.OldestUnprocessedEvent != nil {
		t.Fatalf("fresh tenant: %+v", s)
	}
	if s.DBSizeBytes <= 0 {
		t.Fatalf("db size = %d", s.DBSizeBytes)
	}
}
