package postgres

import (
	"context"
	"testing"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

func listed(t *testing.T, st *Store, scope domain.Scope, q domain.MemoryQuery) []string {
	t.Helper()
	rows, err := st.ListMemories(context.Background(), scope, q)
	if err != nil {
		t.Fatalf("%+v: %v", q, err)
	}
	out := []string{}
	for _, m := range rows {
		out = append(out, m.Content)
	}
	return out
}

func TestListMemoriesShowsWhatIsStoredAndWhereItCameFrom(t *testing.T) {
	ctx := context.Background()
	st, dsn := newTestStore(t)
	session := newSession(t, st)
	turn := newEvent(session, event.KindTurn, "Lan owns Atlas")
	turn.TurnID = "t1"
	other := newEvent(session, event.KindTurn, "It is 100% ready")
	other.TurnID = "t2"
	decision := newEvent(session, event.KindDecision, "Use PostgreSQL.")
	decision.Decision = &event.Decision{Status: "accepted"}
	appendAll(t, st, turn, other, decision)
	owns := acceptFact(t, st, domain.FactInput{Statement: "Lan owns Atlas.", Subject: "Lan", Predicate: "owns", Object: "Atlas", Confidence: .9}, turn.EventID)
	acceptFact(t, st, domain.FactInput{Statement: "Atlas is 100% ready.", Confidence: .9}, other.EventID)
	if _, err := st.InsertCandidate(ctx, testScope, domain.CandidateInput{Kind: "fact", DedupeKey: "wait", Confidence: .4,
		Payload: []byte(`{"statement": "Lan may move."}`), SourceEventIDs: []string{turn.EventID}}); err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct {
		q    domain.MemoryQuery
		want int
	}{
		"facts":                   {domain.MemoryQuery{Kind: domain.ListFacts}, 2},
		"current facts":           {domain.MemoryQuery{Kind: domain.ListFacts, Status: "current"}, 2},
		"past facts":              {domain.MemoryQuery{Kind: domain.ListFacts, Status: "past"}, 0},
		"facts of a session":      {domain.MemoryQuery{Kind: domain.ListFacts, SessionID: session}, 2},
		"facts of a turn":         {domain.MemoryQuery{Kind: domain.ListFacts, SessionID: session, TurnID: "t1"}, 1},
		"one id":                  {domain.MemoryQuery{Kind: domain.ListFacts, IDs: []string{owns.FactID}}, 1},
		"text":                    {domain.MemoryQuery{Kind: domain.ListFacts, Text: "OWNS"}, 1},
		"a percent sign is text":  {domain.MemoryQuery{Kind: domain.ListFacts, Text: "0%"}, 1},
		"an underscore is text":   {domain.MemoryQuery{Kind: domain.ListFacts, Text: "_"}, 0},
		"decisions":               {domain.MemoryQuery{Kind: domain.ListDecisions, Status: "accepted", SessionID: session}, 1},
		"decisions not proposed":  {domain.MemoryQuery{Kind: domain.ListDecisions, Status: "proposed"}, 0},
		"lessons":                 {domain.MemoryQuery{Kind: domain.ListLessons, SessionID: session}, 0},
		"candidates of a turn":    {domain.MemoryQuery{Kind: domain.ListCandidates, Status: "pending", SessionID: session, TurnID: "t1", Text: "may"}, 1},
		"candidates of the other": {domain.MemoryQuery{Kind: domain.ListCandidates, Status: "pending", SessionID: session, TurnID: "t2"}, 0},
	} {
		if got := listed(t, st, testScope, tc.q); len(got) != tc.want {
			t.Errorf("%s = %q, want %d", name, got, tc.want)
		}
	}

	first, err := st.ListMemories(ctx, testScope, domain.MemoryQuery{Kind: domain.ListFacts, Limit: 1})
	if err != nil || len(first) != 1 {
		t.Fatal(first, err)
	}
	next := listed(t, st, testScope, domain.MemoryQuery{Kind: domain.ListFacts, Limit: 1, Before: domain.SessionCursor{StartedAt: first[0].CreatedAt, ID: first[0].ID}})
	if len(next) != 1 || next[0] == first[0].Content {
		t.Errorf("the second page is %q after %q", next, first[0].Content)
	}

	overview, err := st.MemoryOverview(ctx, testScope)
	if err != nil {
		t.Fatal(err)
	}
	if overview.Facts != 2 || overview.PendingCandidates != 1 || overview.Decisions != 1 || len(overview.Agents) != 1 || overview.Agents[0].Events != 4 {
		t.Errorf("overview = %+v", overview)
	}

	const stranger, otherTenant = "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9caa", "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9cbb"
	db := testpg.SQL(t, dsn)
	exec(t, db, `INSERT INTO users (id, tenant_id, external_ref) VALUES ($1, $2, 'stranger')`, stranger, testTenant)
	exec(t, db, `INSERT INTO tenants (id, slug, name) VALUES ($1, 'other', 'Other')`, otherTenant)
	for _, scope := range []domain.Scope{{TenantID: testTenant, UserID: stranger}, {TenantID: otherTenant, UserID: testUser}} {
		for kind := range memoryLists {
			if got := listed(t, st, scope, domain.MemoryQuery{Kind: kind}); len(got) != 0 {
				t.Errorf("%+v sees %q", scope, got)
			}
		}
		if got, err := st.MemoryOverview(ctx, scope); err != nil || got.Facts+got.PendingCandidates+got.Decisions != 0 || len(got.Agents) != 0 {
			t.Errorf("%+v sees %+v, %v", scope, got, err)
		}
	}

	if _, err := st.Forget(ctx, testScope, domain.ForgetSelector{SessionID: session}, false); err != nil {
		t.Fatal(err)
	}
	for kind := range memoryLists {
		if got := listed(t, st, testScope, domain.MemoryQuery{Kind: kind}); len(got) != 0 {
			t.Errorf("forgotten %s still listed: %q", kind, got)
		}
	}
}
