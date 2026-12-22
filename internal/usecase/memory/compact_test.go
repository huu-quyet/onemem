package memory

import (
	"context"
	"strings"
	"testing"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/testkit/storetest"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

func newStore(t *testing.T) (*postgres.Store, domain.Scope) {
	t.Helper()
	ctx := context.Background()
	path := testpg.DSN(t)
	st, err := postgres.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	scope := domain.Scope{TenantID: auth.SeedTenantID, UserID: auth.SeedUserID, AgentID: "claude-code"}
	if _, err := st.AppendEvents(ctx, scope, storetest.Fixtures(t), false); err != nil {
		t.Fatal(err)
	}
	return st, scope
}

func TestCompactWritesGenerations(t *testing.T) {
	st, scope := newStore(t)
	ctx := context.Background()
	sessionID := "0190f3a2-1000-7c4e-9b21-000000000001"

	first, err := Compact(ctx, st, scope, sessionID, 2000)
	if err != nil {
		t.Fatal(err)
	}
	if first.Generation != 1 || first.Tokens == 0 || first.EpochCold < 2 {
		t.Fatalf("first compact = %+v", first)
	}
	if !strings.Contains(first.Summary, "-") {
		t.Fatalf("summary is not bullet text: %q", first.Summary)
	}

	second, err := Compact(ctx, st, scope, sessionID, 2000)
	if err != nil {
		t.Fatal(err)
	}
	if second.Generation != 2 {
		t.Fatalf("second generation = %d, want 2", second.Generation)
	}

	// Source events stay in the journal: 9 fixtures + 2 pre/post events.
	evs, err := st.EventsBySession(ctx, scope, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) < 11 {
		t.Fatalf("events = %d, want at least 11 (journal keeps sources)", len(evs))
	}
}

func TestSummarize(t *testing.T) {
	evs := storetest.Fixtures(t)
	got, n := Summarize(evs, 1000)
	if got == "" || n == 0 || !strings.HasPrefix(got, "- ") {
		t.Fatalf("unexpected summary: %q", got)
	}
	if strings.Contains(got, "\x00") {
		t.Fatal("control characters leaked into summary")
	}
}
