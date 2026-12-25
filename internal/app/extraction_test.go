package app

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/testkit/storetest"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
	"github.com/huu-quyet/onemem/internal/usecase/consolidate"
)

// The worker serves every tenant, so auto-accept, the budget and the switch that
// turns extraction off must come from the tenant's policy, not from the server's.
func TestExtractionFollowsTheTenantPolicy(t *testing.T) {
	ctx := context.Background()
	dsn := testpg.DSN(t)
	st, err := postgres.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	admin, err := postgres.OpenAdmin(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close(ctx) })

	scope := domain.Scope{TenantID: "00000000-0000-0000-0000-000000000001", UserID: "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c02", AgentID: "codex"}
	evs := storetest.Fixtures(t)
	turn, text := evs[0], "Remember that the staging port is 9443"
	turn.EventID, turn.Kind, turn.Role = event.NewUUIDv7(), event.KindTurn, event.RoleUser
	turn.Content, turn.Session, turn.Seq = &text, nil, nil
	if _, err := st.AppendEvents(ctx, scope, append(evs, turn), true); err != nil {
		t.Fatal(err)
	}

	run := func(change func(*policy.Policy)) consolidate.Stats {
		t.Helper()
		pol := policy.Default()
		change(&pol)
		raw, err := json.Marshal(pol)
		if err != nil {
			t.Fatal(err)
		}
		_, version, err := policy.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := admin.ApplyTenantPolicy(ctx, "local", raw, version, "test"); err != nil {
			t.Fatal(err)
		}
		policies := policy.NewResolver(policy.Default(), "fallback", st, 0)
		worker := consolidate.New(st, nil, consolidate.Config{Settings: extractSettings(policies, nil, nil, nil)})
		stats, err := worker.Extract(ctx, scope, domain.Job{Trigger: "manual", SessionID: turn.SessionID})
		if err != nil {
			t.Fatal(err)
		}
		return stats
	}

	off := run(func(p *policy.Policy) { p.Capture.ExtractEnabled = false })
	if off.Candidates != 0 || !slices.Contains(off.Degraded, consolidate.DegradedDisabled) {
		t.Fatalf("extraction turned off by the tenant still ran: %+v", off)
	}
	if held := run(func(*policy.Policy) {}); held.Held == 0 || held.Accepted != 0 {
		t.Fatalf("default policy = %+v, want the candidate held", held)
	}
	auto := run(func(p *policy.Policy) {
		on, floor := true, 0.5
		p.Extract = &policy.ExtractPolicy{AutoAccept: &on, MinConfidence: &floor}
	})
	if auto.Accepted == 0 {
		t.Fatalf("auto_accept in the tenant policy was ignored: %+v", auto)
	}
}
