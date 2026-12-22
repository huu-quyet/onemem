package postgres

import (
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// TestVectorRecallKeepsASmallTenantBesideALargeOne is the guard for the PG
// vector path: the HNSW index is global, so a tenant with thirty facts must
// still get its own hits when another tenant holds fifty thousand.
func TestVectorRecallKeepsASmallTenantBesideALargeOne(t *testing.T) {
	ctx := context.Background()
	dsn := testpg.DSN(t)
	st, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()

	meta, err := st.IndexMeta(ctx)
	if err != nil {
		t.Fatalf("index meta: %v", err)
	}
	dim := meta.Dim
	if dim <= 0 {
		t.Fatalf("index dim = %d", dim)
	}

	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("admin connect: %v", err)
	}
	defer admin.Close(ctx)

	smallTenant := uuid.Must(uuid.NewV7()).String()
	smallUser := uuid.Must(uuid.NewV7()).String()
	if _, err := admin.Exec(ctx,
		`INSERT INTO onemem.tenants (id, slug, name) VALUES ($1,$2,$3)`, smallTenant, "small-"+smallTenant[:8], "Small"); err != nil {
		t.Fatalf("insert tenant: %v", err)
	}
	if _, err := admin.Exec(ctx,
		`INSERT INTO onemem.users (id, tenant_id, external_ref, display_name) VALUES ($1,$2,$3,$4)`,
		smallUser, smallTenant, "small-user", "Small User"); err != nil {
		t.Fatalf("insert user: %v", err)
	}

	queryVec := make([]float32, dim)
	for i := range queryVec {
		queryVec[i] = 0.01
	}
	queryVec[0] = 1
	lit := vectorLiteral(queryVec)

	largeScope := domain.Scope{TenantID: auth.SeedTenantID, UserID: auth.SeedUserID}
	smallScope := domain.Scope{TenantID: smallTenant, UserID: smallUser}

	// A fixed direction for every large-tenant row keeps the bulk insert cheap;
	// the point is the row count, not the vector distribution.
	if err := st.withTenant(ctx, largeScope, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO onemem.memory_facts
			  (id, tenant_id, user_id, agent_id, scope, kind, statement, confidence, valid_from, source_event_ids, embedding)
			SELECT gen_random_uuid(), $1::uuid, $2::uuid, 'claude-code', 'user', 'fact',
			       'large tenant filler ' || g, 0.7, now(), '{}'::uuid[], $3::vector
			  FROM generate_series(1, 50000) AS g`,
			largeScope.TenantID, largeScope.UserID, lit)
		return err
	}); err != nil {
		t.Fatalf("seed large tenant: %v", err)
	}

	if err := st.withTenant(ctx, smallScope, func(tx pgx.Tx) error {
		for i := 0; i < 30; i++ {
			_, err := tx.Exec(ctx, `
				INSERT INTO onemem.memory_facts
				  (id, tenant_id, user_id, agent_id, scope, kind, statement, confidence, valid_from, source_event_ids, embedding)
				VALUES (gen_random_uuid(), $1::uuid, $2::uuid, 'claude-code', 'user', 'fact', $3, 0.9, now(), '{}'::uuid[], $4::vector)`,
				smallScope.TenantID, smallScope.UserID, "small tenant fact "+strconv.Itoa(i), lit)
			if err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed small tenant: %v", err)
	}

	started := time.Now()
	hits, err := st.RecallFactsVector(ctx, smallScope, domain.Query{Limit: 10}, queryVec)
	if err != nil {
		t.Fatalf("vector recall: %v", err)
	}
	t.Logf("small tenant vector recall: %d hits in %s with 50k foreign vectors", len(hits), time.Since(started).Round(time.Millisecond))
	if len(hits) < 10 {
		t.Fatalf("hits = %d, want at least 10", len(hits))
	}
	for _, h := range hits {
		if h.ID == "" {
			t.Fatalf("empty hit: %+v", h)
		}
	}

	// The large tenant must not see the small tenant's rows either.
	large, err := st.RecallFactsVector(ctx, largeScope, domain.Query{Limit: 5}, queryVec)
	if err != nil {
		t.Fatalf("large recall: %v", err)
	}
	if len(large) == 0 {
		t.Fatalf("large tenant got no hits")
	}
	for _, h := range large {
		if h.Statement == "small tenant fact 0" {
			t.Fatalf("cross-tenant vector hit: %s", h.ID)
		}
	}
	if fmt.Sprint(len(large)) == "0" {
		t.Fatalf("unreachable")
	}
}
