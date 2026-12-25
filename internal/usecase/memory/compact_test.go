package memory_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/testkit/storetest"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
	"github.com/huu-quyet/onemem/internal/usecase/memory"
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

	first, err := memory.Compact(ctx, st, scope, sessionID, 2000)
	if err != nil {
		t.Fatal(err)
	}
	if first.Generation != 1 || first.Tokens == 0 || first.EpochCold < 2 {
		t.Fatalf("first compact = %+v", first)
	}
	if !strings.Contains(first.Summary, "-") {
		t.Fatalf("summary is not bullet text: %q", first.Summary)
	}

	second, err := memory.Compact(ctx, st, scope, sessionID, 2000)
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
	got, n := memory.Summarize(evs, 1000)
	if got == "" || n == 0 || !strings.HasPrefix(got, "- ") {
		t.Fatalf("unexpected summary: %q", got)
	}
	if strings.Contains(got, "\x00") {
		t.Fatal("control characters leaked into summary")
	}
}

// forgetDuring summarizes and lets a forget land before the summary is written,
// the way a slow model call does.
type forgetDuring struct {
	t     *testing.T
	st    *postgres.Store
	scope domain.Scope
	event string
	calls int
}

func (f *forgetDuring) Summarize(ctx context.Context, _ domain.Scope, evs []event.Event, target int) memory.Summary {
	f.calls++
	text, n := memory.Summarize(evs, target)
	if f.calls == 1 {
		if _, err := f.st.Forget(ctx, f.scope, domain.ForgetSelector{EventIDs: []string{f.event}}, false); err != nil {
			f.t.Fatal(err)
		}
	}
	return memory.Summary{Text: text, Tokens: n}
}

func TestCompactDoesNotBringBackWhatWasForgottenMeanwhile(t *testing.T) {
	st, scope := newStore(t)
	ctx := context.Background()
	sessionID := "0190f3a2-1000-7c4e-9b21-000000000001"
	secret := "the pin is kestrel9"
	turn := event.Event{
		SchemaVersion: 1, EventID: event.NewUUIDv7(), TenantID: scope.TenantID, UserID: scope.UserID,
		AgentID: scope.AgentID, SessionID: sessionID, Kind: event.KindTurn, Role: event.RoleUser,
		Ts: time.Now().UTC().Format(time.RFC3339Nano), Content: &secret, Provenance: event.Provenance{Adapter: "test"},
	}
	if _, err := st.AppendEvents(ctx, scope, []event.Event{turn}, false); err != nil {
		t.Fatal(err)
	}
	summarizer := &forgetDuring{t: t, st: st, scope: scope, event: turn.EventID}
	res, err := memory.CompactWith(ctx, st, scope, sessionID, 2000, summarizer)
	if err != nil {
		t.Fatal(err)
	}
	if summarizer.calls != 2 || strings.Contains(res.Summary, "kestrel9") {
		t.Fatalf("calls = %d, summary = %q", summarizer.calls, res.Summary)
	}
}

// Each compaction must live on one connection. When the lock holder needed a
// second one, a few concurrent compactions emptied the pool and froze the server.
func TestConcurrentCompactionsDoNotExhaustThePool(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st, err := postgres.Open(ctx, testpg.DSN(t)+"&pool_max_conns=4")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	scope := domain.Scope{TenantID: auth.SeedTenantID, UserID: auth.SeedUserID, AgentID: "claude-code"}
	if _, err := st.AppendEvents(ctx, scope, storetest.Fixtures(t), false); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := memory.Compact(ctx, st, scope, "0190f3a2-1000-7c4e-9b21-000000000001", 2000); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if gen, err := st.MaxCompactionGeneration(ctx, scope, "0190f3a2-1000-7c4e-9b21-000000000001"); err != nil || gen != 16 {
		t.Fatalf("generation = %d, %v", gen, err)
	}
}
