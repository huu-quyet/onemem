package postgres

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/platform/crypto"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// Two copies of one retry can wait for the session row together. The second one
// must see what the first one wrote.
func TestConcurrentRetriesAreDuplicates(t *testing.T) {
	for _, withSeq := range []bool{false, true} {
		st, dsn := newTestStore(t)
		session := newSession(t, st)
		note := newEvent(session, event.KindNote, "kestrel")
		if withSeq {
			seq := int64(5)
			note.Seq = &seq
		}
		gate, err := testpg.SQL(t, dsn).Begin()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := gate.Exec("SELECT 1 FROM sessions WHERE id = $1 FOR UPDATE", session); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var mu sync.Mutex
		accepted, duplicates := 0, 0
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				r, err := st.AppendEvents(context.Background(), testScope, []event.Event{note}, false)
				if err != nil {
					t.Errorf("seq=%v: %v", withSeq, err)
				}
				mu.Lock()
				defer mu.Unlock()
				accepted += len(r.Accepted)
				duplicates += len(r.Duplicates)
			}()
		}
		time.Sleep(300 * time.Millisecond)
		if err := gate.Commit(); err != nil {
			t.Fatal(err)
		}
		wg.Wait()
		if accepted != 1 || duplicates != 3 {
			t.Fatalf("seq=%v: accepted %d, duplicates %d", withSeq, accepted, duplicates)
		}
	}
}

func TestReusedEventIDWithOtherContentIsAConflict(t *testing.T) {
	st, _ := newTestStore(t)
	ctx := context.Background()
	turn := newEvent(newSession(t, st), event.KindTurn, "the port is 9443")
	appendAll(t, st, turn)

	retry := turn
	retry.Ts = time.Now().Add(time.Second).UTC().Format(time.RFC3339Nano)
	r, err := st.AppendEvents(ctx, testScope, []event.Event{retry}, false)
	if err != nil || len(r.Duplicates) != 1 {
		t.Fatalf("retry with a new ts = %+v, %v", r, err)
	}
	other, changed := turn, "the port is 8443"
	other.Content = &changed
	fresh := newEvent(turn.SessionID, event.KindTurn, "written with the conflict")
	if _, err := st.AppendEvents(ctx, testScope, []event.Event{fresh, other}, false); !errors.Is(err, domain.ErrEventConflict) {
		t.Fatalf("err = %v, want ErrEventConflict", err)
	}
	if evs, _ := st.EventsBySession(ctx, testScope, turn.SessionID); len(evs) != 2 {
		t.Fatalf("a conflicting batch wrote %d events", len(evs)-2)
	}
	if _, err := st.Forget(ctx, testScope, domain.ForgetSelector{EventIDs: []string{turn.EventID}}, false); err != nil {
		t.Fatal(err)
	}
	r, err = st.AppendEvents(ctx, testScope, []event.Event{turn}, false)
	if err != nil || len(r.Duplicates) != 1 {
		t.Fatalf("replay of a forgotten event = %+v, %v", r, err)
	}
}

func TestEventsStayInTheirProject(t *testing.T) {
	st, _ := newTestStore(t)
	session := newSession(t, st)
	appendAll(t, st,
		withProject(newEvent(session, event.KindTurn, "kestrel port in project a"), projectA),
		newEvent(session, event.KindTurn, "kestrel preference of the user"))
	for scope, want := range map[domain.Scope]int{testScope: 1, inProject(projectA): 2, inProject(projectB): 1} {
		hits, err := st.RecallEvents(context.Background(), scope, domain.Query{Text: "kestrel"})
		if err != nil || len(hits) != want {
			t.Errorf("project %q: %d hits, %v; want %d", scope.ScopeKey, len(hits), err, want)
		}
	}
}

// The project key must not depend on extra, which encryption makes unreadable
// for SQL.
func TestExtractedFactKeepsItsProjectUnderEncryption(t *testing.T) {
	st, _ := newTestStore(t)
	keys, err := crypto.NewKeyring(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	st.EnableEncryption(keys)
	turn := withProject(newEvent(newSession(t, st), event.KindTurn, "staging uses port 9443"), projectA)
	appendAll(t, st, turn)
	acceptFact(t, st, domain.FactInput{Statement: "staging uses port 9443", Confidence: .9}, turn.EventID)
	if n := len(recallFacts(t, st, inProject(projectA), domain.Query{Text: "staging"})); n != 1 {
		t.Fatalf("own project sees %d facts", n)
	}
	if n := len(recallFacts(t, st, inProject(projectB), domain.Query{Text: "staging"})); n != 0 {
		t.Fatalf("another project sees %d facts", n)
	}
}

func TestIdempotencyKeysArePerUser(t *testing.T) {
	st, _ := newTestStore(t)
	ctx := context.Background()
	rec := domain.IdempotencyRecord{RequestSHA256: []byte("h"), Status: 200, Body: []byte(`{"facts_closed":1}`)}
	if err := st.SaveIdempotency(ctx, testScope, "forget", "job-1", rec, time.Hour); err != nil {
		t.Fatal(err)
	}
	other := testScope
	other.UserID = uuid.NewString()
	if _, found, err := st.LookupIdempotency(ctx, other, "forget", "job-1"); err != nil || found {
		t.Fatalf("another user's record: found=%v err=%v", found, err)
	}
	if _, found, err := st.LookupIdempotency(ctx, testScope, "forget", "job-1"); err != nil || !found {
		t.Fatalf("own record: found=%v err=%v", found, err)
	}
}
