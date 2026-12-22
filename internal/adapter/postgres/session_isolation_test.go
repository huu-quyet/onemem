package postgres

import (
	"context"
	"errors"
	"testing"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/testkit/storetest"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// Two users of one tenant share every table. A second user must not read, list,
// resolve, extend or inspect the compaction state of the first user's session.
func TestSessionIsIsolatedBetweenUsersOfOneTenant(t *testing.T) {
	ctx := context.Background()
	dsn := testpg.DSN(t)
	st := openTestStore(t, dsn)
	other := "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9cee"
	if _, err := testpg.SQL(t, dsn).Exec(`INSERT INTO users (id, tenant_id, external_ref) VALUES ($1, $2, 'other')`, other, testTenant); err != nil {
		t.Fatal(err)
	}
	owner := domain.Scope{TenantID: testTenant, UserID: testUser, AgentID: "claude-code"}
	intruder := domain.Scope{TenantID: testTenant, UserID: other, AgentID: "claude-code"}

	evs := storetest.Fixtures(t)
	if _, err := st.AppendEvents(ctx, owner, evs, true); err != nil {
		t.Fatalf("append: %v", err)
	}
	sessionID := evs[0].SessionID
	if own, err := st.EventsBySession(ctx, owner, sessionID); err != nil || len(own) == 0 {
		t.Fatalf("owner read = %d, %v", len(own), err)
	}

	for name, want := range map[string]error{"start": domain.ErrSessionMismatch, "turn": domain.ErrUnknownSession} {
		text := "injected"
		ev := event.Event{
			SchemaVersion: 1, EventID: event.NewUUIDv7(), TenantID: testTenant, UserID: other,
			AgentID: evs[0].AgentID, SessionID: sessionID, Ts: evs[0].Ts, Provenance: evs[0].Provenance,
			Kind: event.KindTurn, Role: event.RoleUser, Content: &text,
		}
		if name == "start" {
			ev.Kind, ev.Role, ev.Content = event.KindSessionStart, "", nil
			ev.Session = &event.Session{Source: event.SourceStartup}
		}
		if _, err := st.AppendEvents(ctx, intruder, []event.Event{ev}, true); !errors.Is(err, want) {
			t.Errorf("another user appends a %s: %v, want %v", name, err, want)
		}
	}

	if _, err := st.GetSession(ctx, intruder, sessionID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("GetSession by another user: err = %v, want ErrNotFound", err)
	}
	if got, err := st.EventsBySession(ctx, intruder, sessionID); err != nil || len(got) != 0 {
		t.Fatalf("EventsBySession by another user = %d events, %v", len(got), err)
	}
	if got, err := st.ListSessions(ctx, intruder); err != nil || len(got) != 0 {
		t.Fatalf("ListSessions by another user = %d, %v", len(got), err)
	}
	host := evs[0].Provenance.HostSessionID
	if host == "" {
		host = sessionID
	}
	if got, err := st.SearchSessions(ctx, intruder, domain.SessionQuery{AgentID: evs[0].AgentID, HostSessionID: host}); err != nil || len(got) != 0 {
		t.Fatalf("SearchSessions by another user = %d, %v", len(got), err)
	}
	ownGen, err := st.MaxCompactionGeneration(ctx, owner, sessionID)
	if err != nil {
		t.Fatalf("owner generation: %v", err)
	}
	if gen, err := st.MaxCompactionGeneration(ctx, intruder, sessionID); err != nil || gen != 0 {
		t.Fatalf("MaxCompactionGeneration by another user = %d, %v (owner %d)", gen, err, ownGen)
	}
	for _, text := range []string{"PostgreSQL", "pgvector"} {
		hits, err := st.RecallEvents(ctx, intruder, domain.Query{Text: text, Limit: 10})
		if err != nil {
			t.Fatalf("RecallEvents by another user: %v", err)
		}
		for _, h := range hits {
			if h.SessionID == sessionID {
				t.Fatalf("RecallEvents by another user found %q in the owner's session", text)
			}
		}
	}
}
