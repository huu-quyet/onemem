package postgres

import (
	"context"
	"testing"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// A row the model cannot embed must not come back at the head of every pass.
func TestDeferredRowsLeaveTheQueue(t *testing.T) {
	ctx := context.Background()
	st, dsn := newTestStore(t)
	session := newSession(t, st)
	ev := newEvent(session, event.KindTurn, "source")
	appendAll(t, st, ev)
	acceptFact(t, st, domain.FactInput{Statement: "a poison statement", Confidence: .9}, ev.EventID)
	own, err := st.PutSkill(ctx, testScope, domain.SkillInput{Name: "own-skill", Description: "Own.", Content: "steps"})
	if err != nil {
		t.Fatal(err)
	}
	sharer := testScope
	sharer.CanShare = true
	shared, err := st.PutSkill(ctx, sharer, domain.SkillInput{Name: "shared-skill", Description: "Shared.", Content: "steps", Owner: domain.Owner{Kind: domain.OwnerTenant}})
	if err != nil {
		t.Fatal(err)
	}

	facts, err := st.PendingEmbeddings(ctx, 10)
	if err != nil || len(facts) != 1 {
		t.Fatalf("pending facts = %v, %v", facts, err)
	}
	if err := st.DeferEmbedding(ctx, testScope, domain.EmbeddingKindFact, facts[0].FactID); err != nil {
		t.Fatal(err)
	}
	rows, err := st.PendingRegistryEmbeddings(ctx, 10)
	if err != nil || len(rows) != 2 {
		t.Fatalf("pending registry = %v, %v", rows, err)
	}
	for _, r := range rows {
		if r.ID != own.ID && r.ID != shared.ID {
			t.Fatalf("unexpected row %+v", r)
		}
		if err := st.DeferEmbedding(ctx, domain.Scope{TenantID: r.TenantID, UserID: r.UserID}, r.Kind, r.ID); err != nil {
			t.Fatal(err)
		}
	}
	facts, _ = st.PendingEmbeddings(ctx, 10)
	rows, _ = st.PendingRegistryEmbeddings(ctx, 10)
	if len(facts) != 0 || len(rows) != 0 {
		t.Fatalf("deferred rows are still queued: %v %v", facts, rows)
	}
	if _, err := testpg.SQL(t, dsn).Exec("UPDATE onemem.memory_facts SET embed_after = now() - interval '1 second'"); err != nil {
		t.Fatal(err)
	}
	if facts, err = st.PendingEmbeddings(ctx, 10); err != nil || len(facts) != 1 {
		t.Fatalf("the fact did not come back: %v, %v", facts, err)
	}
}
