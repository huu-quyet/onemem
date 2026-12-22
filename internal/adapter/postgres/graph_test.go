package postgres

import (
	"context"
	"testing"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// TestRecallFactsGraphExpandsFromEntity proves the entity-graph source is a real
// retrieval path, not an inert stub: a fact linked to an entity named in the
// query is returned even when its statement does not contain the query text.
func TestRecallFactsGraphExpandsFromEntity(t *testing.T) {
	ctx := context.Background()
	dsn := testpg.DSN(t)
	st := openTestStore(t, dsn)

	const (
		tenant = "00000000-0000-0000-0000-000000000001"
		user   = "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c02"
		factID = "00000000-0000-0000-0000-0000000000a1"
		entID  = "00000000-0000-0000-0000-0000000000b1"
	)
	db := testpg.SQL(t, dsn)

	// The fact statement deliberately omits "Ada"; only the entity link ties
	// them together, so a hit can only come from the graph source.
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatalf("exec %q: %v", q, err)
		}
	}
	exec(`INSERT INTO entities (id, tenant_id, user_id, name, entity_type) VALUES ($1, $2, $3, 'Ada Lovelace', 'person')`, entID, tenant, user)
	exec(`INSERT INTO memory_facts (id, tenant_id, user_id, statement, confidence) VALUES ($1, $2, $3, 'wrote the first algorithm', 0.9)`, factID, tenant, user)
	exec(`INSERT INTO fact_entities (tenant_id, fact_id, entity_id, role) VALUES ($1, $2, $3, 'subject')`, tenant, factID, entID)

	scope := domain.Scope{TenantID: tenant, UserID: user}
	hits, err := st.RecallFactsGraph(ctx, scope, domain.Query{Text: "Ada", Limit: 8})
	if err != nil {
		t.Fatalf("graph recall: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("graph hits = %d, want 1 (entity link did not expand)", len(hits))
	}
	if hits[0].ID != factID {
		t.Fatalf("graph hit id = %s, want %s", hits[0].ID, factID)
	}

	// A query naming no entity returns nothing: the source is bounded by the
	// matched entities, not a table scan.
	none, err := st.RecallFactsGraph(ctx, scope, domain.Query{Text: "zebra", Limit: 8})
	if err != nil {
		t.Fatalf("graph recall (no match): %v", err)
	}
	if len(none) != 0 {
		t.Fatalf("graph hits for an unmatched query = %d, want 0", len(none))
	}
}
