package postgres

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

const (
	projectA = "prj_aaaaaaaaaaaaaaaa"
	projectB = "prj_bbbbbbbbbbbbbbbb"
)

var testScope = domain.Scope{TenantID: testTenant, UserID: testUser}

func inProject(key string) domain.Scope {
	s := testScope
	s.ScopeKey = key
	return s
}

func newTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	dsn := testpg.DSN(t)
	return openTestStore(t, dsn), dsn
}

func newEvent(session string, kind event.Kind, content string) event.Event {
	ev := event.Event{
		SchemaVersion: 1, EventID: event.NewUUIDv7(), TenantID: testTenant, UserID: testUser, AgentID: "agent",
		SessionID: session, Kind: kind, Ts: time.Now().UTC().Format(time.RFC3339Nano),
		Provenance: event.Provenance{Adapter: "test"},
	}
	if content != "" {
		ev.Content = &content
	}
	if kind == event.KindTurn {
		ev.Role = event.RoleUser
	}
	return ev
}

func withProject(ev event.Event, key string) event.Event {
	ev.Extra = map[string]json.RawMessage{"x-exp.scope_key": json.RawMessage(`"` + key + `"`)}
	return ev
}

func withRetention(ev event.Event, class string) event.Event {
	ev.Privacy = &event.Privacy{RetentionClass: class}
	return ev
}

func appendAll(t *testing.T, st *Store, evs ...event.Event) {
	t.Helper()
	if _, err := st.AppendEvents(context.Background(), testScope, evs, false); err != nil {
		t.Fatal(err)
	}
}

func newSession(t *testing.T, st *Store) string {
	t.Helper()
	id := event.NewUUIDv7()
	appendAll(t, st, newEvent(id, event.KindSessionStart, ""))
	return id
}

func newCandidate(t *testing.T, st *Store, key string, sources ...string) string {
	t.Helper()
	ctx := context.Background()
	ok, err := st.InsertCandidate(ctx, testScope, domain.CandidateInput{Kind: "fact", DedupeKey: key, Confidence: .9, SourceEventIDs: sources})
	if err != nil || !ok {
		t.Fatalf("insert candidate %q: %v, %v", key, ok, err)
	}
	list, err := st.Candidates(ctx, testScope, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range list {
		if c.DedupeKey == key {
			return c.ID
		}
	}
	t.Fatalf("candidate %q was not stored", key)
	return ""
}

func acceptFact(t *testing.T, st *Store, in domain.FactInput, sources ...string) domain.ConsolidationResult {
	t.Helper()
	res, err := st.AcceptCandidate(context.Background(), testScope, newCandidate(t, st, event.NewUUIDv7(), sources...), in)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func recallFacts(t *testing.T, st *Store, scope domain.Scope, q domain.Query) []domain.FactHit {
	t.Helper()
	hits, err := st.RecallFacts(context.Background(), scope, q)
	if err != nil {
		t.Fatal(err)
	}
	return hits
}
