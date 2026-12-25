package postgres

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
)

// Recall reads journal turns as well as facts, so a fact that is erased alone
// comes back in the words of its source.
func TestForgetFactErasesItsSource(t *testing.T) {
	ctx := context.Background()
	st, dsn := newTestStore(t)
	session := newSession(t, st)
	turn := newEvent(session, event.KindTurn, "my pin is "+secretWord)
	other := newEvent(session, event.KindTurn, "the train leaves at nine")
	appendAll(t, st, turn, other)
	fact := acceptFact(t, st, domain.FactInput{Statement: "pin: " + secretWord, Subject: "user", Predicate: "pin", Object: secretWord, Confidence: .9}, turn.EventID)

	preview, err := st.Forget(ctx, testScope, domain.ForgetSelector{FactIDs: []string{fact.FactID}}, true)
	if err != nil {
		t.Fatal(err)
	}
	if preview.Tombstones != 1 || preview.FactsClosed != 1 {
		t.Fatalf("the preview does not count the source: %+v", preview)
	}
	if _, err := st.Forget(ctx, testScope, domain.ForgetSelector{FactIDs: []string{fact.FactID}}, false); err != nil {
		t.Fatal(err)
	}
	if got := remains(t, dsn); len(got) != 0 {
		t.Fatalf("still in %v", got)
	}
	hits, err := st.RecallEvents(ctx, testScope, domain.Query{Text: "train", Limit: 5})
	if err != nil || len(hits) != 1 {
		t.Fatalf("an unrelated turn was lost: %v, %v", hits, err)
	}
}

// A turn nothing was extracted from is still recalled, so a query has to reach it.
func TestForgetQueryReachesTurnsWithoutFacts(t *testing.T) {
	ctx := context.Background()
	st, dsn := newTestStore(t)
	session := newSession(t, st)
	appendAll(t, st,
		newEvent(session, event.KindTurn, "my pin is "+secretWord),
		newEvent(session, event.KindTurn, "the train leaves at nine"))
	sel := domain.ForgetSelector{Query: "pin " + secretWord}

	foreign := testScope
	foreign.UserID = event.NewUUIDv7()
	if res, err := st.Forget(ctx, foreign, sel, false); err == nil && res.Tombstones != 0 {
		t.Fatalf("another user's query reached the turn: %+v", res)
	}
	preview, err := st.Forget(ctx, testScope, sel, true)
	if err != nil || preview.Tombstones != 1 {
		t.Fatalf("preview = %+v, %v", preview, err)
	}
	if hits, err := st.RecallEvents(ctx, testScope, domain.Query{Text: secretWord, Limit: 5}); err != nil || len(hits) != 1 {
		t.Fatalf("the preview removed the turn: %v, %v", hits, err)
	}
	if _, err := st.Forget(ctx, testScope, sel, false); err != nil {
		t.Fatal(err)
	}
	if got := remains(t, dsn); len(got) != 0 {
		t.Fatalf("still in %v", got)
	}
	if hits, err := st.RecallEvents(ctx, testScope, domain.Query{Text: "train", Limit: 5}); err != nil || len(hits) != 1 {
		t.Fatalf("an unrelated turn was lost: %v, %v", hits, err)
	}
}

func namedSession(t *testing.T, st *Store, agent, name, text string) string {
	t.Helper()
	id := event.HostSessionID(testTenant, testUser, agent, name)
	start := event.HostSessionStart(testTenant, testUser, agent, id)
	turn := newEvent(id, event.KindTurn, text)
	start.Ts, start.Provenance = turn.Ts, event.Provenance{Adapter: "test", HostSessionID: name}
	turn.AgentID = agent
	appendAll(t, st, start, turn)
	return id
}

func TestForgetSessionByItsName(t *testing.T) {
	ctx := context.Background()
	st, _ := newTestStore(t)
	mine := namedSession(t, st, "agent-a", "chat-1", "alpha")
	namedSession(t, st, "agent-b", "chat-1", "beta")
	sel := domain.ForgetSelector{SessionID: "chat-1"}

	if _, err := st.Forget(ctx, testScope, sel, false); !errors.Is(err, domain.ErrBadSelector) {
		t.Fatalf("an ambiguous name gave %v", err)
	}
	scope := testScope
	scope.AgentID = "agent-a"
	res, err := st.Forget(ctx, scope, sel, false)
	if err != nil || res.Tombstones != 2 {
		t.Fatalf("forget by name = %+v, %v", res, err)
	}
	for query, want := range map[string]int{"alpha": 0, "beta": 1} {
		hits, err := st.RecallEvents(ctx, testScope, domain.Query{Text: query, Limit: 5})
		if err != nil || len(hits) != want {
			t.Errorf("%s: %d hits, %v, want %d", query, len(hits), err, want)
		}
	}
	for _, unknown := range []string{"chat-9", event.NewUUIDv7()} {
		if _, err := st.Forget(ctx, testScope, domain.ForgetSelector{SessionID: unknown}, false); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("unknown session %q gave %v", unknown, err)
		}
	}
	// A foreign session is as unknown as a missing one.
	foreign := testScope
	foreign.UserID = event.NewUUIDv7()
	if _, err := st.Forget(ctx, foreign, domain.ForgetSelector{SessionID: mine}, false); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("foreign session gave %v", err)
	}
}

func TestSessionStatusFollowsTheJournal(t *testing.T) {
	ctx := context.Background()
	st, _ := newTestStore(t)
	id := newSession(t, st)
	status := func() domain.Session {
		t.Helper()
		all, err := st.ListSessions(ctx, testScope)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(all, func(s domain.Session) bool { return s.ID == id })
		return all[i]
	}
	end := newEvent(id, event.KindSessionEnd, "")
	end.Session = &event.Session{Reason: "done"}
	appendAll(t, st, end)
	if s := status(); s.Status != "ended" || s.EndedAt == nil {
		t.Fatalf("after session_end: %+v", s)
	}
	appendAll(t, st, newEvent(id, event.KindTurn, "one more thing"))
	if s := status(); s.Status != "active" || s.EndedAt != nil {
		t.Fatalf("after another turn: %+v", s)
	}
}
