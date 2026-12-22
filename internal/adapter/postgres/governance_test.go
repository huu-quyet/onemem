package postgres

import (
	"context"
	"testing"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/testkit/storetest"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
	"github.com/huu-quyet/onemem/internal/usecase/memory"
)

func TestForgetAndCompactPostgres(t *testing.T) {
	ctx := context.Background()
	dsn := testpg.DSN(t)
	st, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()

	scope := domain.Scope{TenantID: auth.SeedTenantID, UserID: auth.SeedUserID, AgentID: "claude-code"}
	if _, err := st.AppendEvents(ctx, scope, storetest.Fixtures(t), false); err != nil {
		t.Fatalf("seed: %v", err)
	}
	sessionID := "0190f3a2-1000-7c4e-9b21-000000000001"

	// dry_run reports the same counts but leaves facts readable.
	dry, err := st.Forget(ctx, scope, domain.ForgetSelector{SessionID: sessionID}, true)
	if err != nil {
		t.Fatalf("dry-run forget: %v", err)
	}
	if dry.Tombstones != 9 || dry.FactsClosed != 1 {
		t.Fatalf("dry-run = %+v", dry)
	}
	if facts, err := st.RecallFacts(ctx, scope, domain.Query{Text: "PostgreSQL", Limit: 5}); err != nil || len(facts) != 1 {
		t.Fatalf("dry-run removed facts: %d %v", len(facts), err)
	}

	_, before, err := st.Epochs(ctx, scope)
	if err != nil {
		t.Fatalf("epochs: %v", err)
	}
	res, err := st.Forget(ctx, scope, domain.ForgetSelector{SessionID: sessionID}, false)
	if err != nil {
		t.Fatalf("forget: %v", err)
	}
	if res.Tombstones != 9 || res.FactsClosed != 1 {
		t.Fatalf("forget = %+v", res)
	}
	_, after, err := st.Epochs(ctx, scope)
	if err != nil {
		t.Fatalf("epochs: %v", err)
	}
	if after != before+1 {
		t.Fatalf("epoch_hot = %d, want %d", after, before+1)
	}
	if facts, err := st.RecallFacts(ctx, scope, domain.Query{Text: "PostgreSQL", Limit: 5}); err != nil || len(facts) != 0 {
		t.Fatalf("forget left facts: %d %v", len(facts), err)
	}

	if _, err := memory.Compact(ctx, st, scope, sessionID, 2000); err != nil {
		t.Fatalf("compact: %v", err)
	}
	if gen, err := st.MaxCompactionGeneration(ctx, scope, sessionID); err != nil || gen != 1 {
		t.Fatalf("generation = %d %v", gen, err)
	}
}
