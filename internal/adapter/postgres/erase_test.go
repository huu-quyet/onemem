package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
	"github.com/huu-quyet/onemem/internal/usecase/memory"
)

func execSQL(t *testing.T, dsn, query string, args ...any) {
	t.Helper()
	if _, err := testpg.SQL(t, dsn).Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

const secretWord = "kestrel9"

// everywhere stores one sentence and derives every kind of memory from it.
func everywhere(t *testing.T, st *Store, retention string) (session string, ev event.Event) {
	t.Helper()
	ctx := context.Background()
	session = newSession(t, st)
	ev = newEvent(session, event.KindNote, "the pin is "+secretWord)
	ev.Extra = map[string]json.RawMessage{"x-exp.lesson": json.RawMessage(`{"mistake":"shared ` + secretWord + `","guard":"keep it"}`)}
	turn := newEvent(session, event.KindTurn, "my pin is "+secretWord)
	if retention != "" {
		ev, turn = withRetention(ev, retention), withRetention(turn, retention)
	}
	appendAll(t, st, turn, ev)
	for i, value := range []string{secretWord, "other"} {
		src := ev.EventID
		if i > 0 {
			later := saidAt(newEvent(session, event.KindTurn, "new pin"), time.Now())
			appendAll(t, st, later)
			src = later.EventID
		}
		// The first value is replaced by the second and lives on as history.
		acceptFact(t, st, domain.FactInput{Statement: "pin: " + value, Subject: "user", Predicate: "pin", Object: value, Confidence: .9}, src)
	}
	_, err := st.InsertCandidate(ctx, testScope, domain.CandidateInput{Kind: "fact", DedupeKey: event.NewUUIDv7(),
		Payload: []byte(`{"statement":"` + secretWord + `"}`), SourceEventIDs: []string{turn.EventID}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := memory.Compact(ctx, st, testScope, session, 1024); err != nil {
		t.Fatal(err)
	}
	if _, err := memory.RebuildEpisodes(ctx, st, testScope, session); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PutProfile(ctx, testScope, domain.ProfileInput{Content: []byte("{}"), Rendered: "pin " + secretWord,
		SourceEventIDs: []string{turn.EventID}}); err != nil {
		t.Fatal(err)
	}
	return session, ev
}

// remains lists the tables that still hold the word, read past row security.
func remains(t *testing.T, dsn string) []string {
	t.Helper()
	db := testpg.SQL(t, dsn)
	var out []string
	for _, table := range []string{"events", "memory_facts", "memory_candidates", "episodes", "lessons", "profiles", "entities", "idempotency_keys", "skills", "procedures", "procedure_runs"} {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM onemem.` + table + ` AS r WHERE to_jsonb(r)::text LIKE '%` + secretWord + `%'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			out = append(out, table)
		}
	}
	return out
}

func TestForgetLeavesNoCopy(t *testing.T) {
	ctx := context.Background()
	for name, selector := range map[string]func(session string) domain.ForgetSelector{
		"session": func(s string) domain.ForgetSelector { return domain.ForgetSelector{SessionID: s} },
		"events":  func(s string) domain.ForgetSelector { return domain.ForgetSelector{} },
	} {
		t.Run(name, func(t *testing.T) {
			st, dsn := newTestStore(t)
			session, _ := everywhere(t, st, "")
			if got := remains(t, dsn); len(got) < 6 {
				t.Fatalf("the fixture reaches only %v", got)
			}
			sel := selector(session)
			if name == "events" {
				evs, err := st.EventsBySession(ctx, testScope, session)
				if err != nil {
					t.Fatal(err)
				}
				for _, ev := range evs {
					if ev.Kind != event.KindCompaction && ev.Content != nil && strings.Contains(*ev.Content, secretWord) {
						sel.EventIDs = append(sel.EventIDs, ev.EventID)
					}
				}
			}
			if _, err := st.Forget(ctx, testScope, sel, true); err != nil {
				t.Fatal(err)
			}
			if got := remains(t, dsn); len(got) < 6 {
				t.Fatalf("a dry run erased rows: %v", got)
			}
			if _, err := st.Forget(ctx, testScope, sel, false); err != nil {
				t.Fatal(err)
			}
			if got := remains(t, dsn); len(got) != 0 {
				t.Fatalf("still in %v", got)
			}
			if n, err := st.MaxCompactionGeneration(ctx, testScope, session); err != nil || n != 1 {
				t.Fatalf("generation = %d, %v", n, err)
			}
		})
	}
}

func TestPurgeLeavesNoCopy(t *testing.T) {
	ctx := context.Background()
	st, dsn := newTestStore(t)
	everywhere(t, st, "short")
	due, err := st.DueForPurge(ctx, -time.Hour, 10)
	if err != nil || len(due) != 1 {
		t.Fatalf("due = %v, %v", due, err)
	}
	if _, err := st.PurgeShortRetention(ctx, testTenant, 100, -time.Hour); err != nil {
		t.Fatal(err)
	}
	if got := remains(t, dsn); len(got) != 0 {
		t.Fatalf("still in %v", got)
	}
	if due, err = st.DueForPurge(ctx, -time.Hour, 10); err != nil || len(due) != 0 {
		t.Fatalf("a purged tenant is due again: %v, %v", due, err)
	}
	pending, err := st.PendingEmbeddings(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pending {
		if text, _ := st.FactStatement(ctx, testScope, p.FactID); strings.Contains(text, "REDACTED") {
			t.Fatal("a purged fact waits for an embedding")
		}
	}
}

func TestHeldFactSurvivesBeforeAndPurge(t *testing.T) {
	ctx := context.Background()
	st, _ := newTestStore(t)
	session := newSession(t, st)
	held := withRetention(newEvent(session, event.KindTurn, "contract"), "legal_hold")
	short := withRetention(newEvent(session, event.KindTurn, "contract again"), "short")
	appendAll(t, st, held, short)
	acceptFact(t, st, domain.FactInput{Statement: "contract kestrel", Confidence: .9}, held.EventID)
	acceptFact(t, st, domain.FactInput{Statement: "contract kestrel", Confidence: .9}, short.EventID)
	before := time.Now().Add(time.Hour)
	if _, err := st.Forget(ctx, testScope, domain.ForgetSelector{Before: &before}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PurgeShortRetention(ctx, testTenant, 100, -time.Hour); err != nil {
		t.Fatal(err)
	}
	if hits := recallFacts(t, st, testScope, domain.Query{Text: "kestrel"}); len(hits) != 1 {
		t.Fatalf("hits = %+v, want the held fact", hits)
	}
}

func TestForgetLessonTakesItsFact(t *testing.T) {
	ctx := context.Background()
	st, _ := newTestStore(t)
	ev := newEvent(newSession(t, st), event.KindNote, "never deploy kestrel on friday")
	ev.Extra = map[string]json.RawMessage{"x-exp.lesson": json.RawMessage(`{"mistake":"m","guard":"g"}`)}
	appendAll(t, st, ev)
	lessons, err := st.RecallLessons(ctx, testScope, domain.Query{Text: "kestrel"})
	if err != nil || len(lessons) != 1 {
		t.Fatalf("lessons = %v, %v", lessons, err)
	}
	if _, err := st.Forget(ctx, testScope, domain.ForgetSelector{FactIDs: []string{lessons[0].ID}}, false); err != nil {
		t.Fatal(err)
	}
	if hits := recallFacts(t, st, testScope, domain.Query{Text: "kestrel"}); len(hits) != 0 {
		t.Fatalf("the fact of the same note survived: %+v", hits)
	}
}

func TestStaleEpisodeRebuildDoesNotRestoreText(t *testing.T) {
	ctx := context.Background()
	st, dsn := newTestStore(t)
	session := newSession(t, st)
	appendAll(t, st, newEvent(session, event.KindTurn, "pin "+secretWord))
	read, err := st.EventsBySession(ctx, testScope, session)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Forget(ctx, testScope, domain.ForgetSelector{SessionID: session}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ReplaceEpisodes(ctx, testScope, session, domain.BuildEpisodes(testScope, read)); err != nil {
		t.Fatal(err)
	}
	if got := remains(t, dsn); len(got) != 0 {
		t.Fatalf("still in %v", got)
	}
}

// A forget and the writers of derived rows meet in every order. Whoever is
// first, no copy is left once both are done.
func TestForgetRacesWithWriters(t *testing.T) {
	ctx := context.Background()
	st, dsn := newTestStore(t)
	for range 15 {
		session := newSession(t, st)
		ev := newEvent(session, event.KindTurn, "pin "+secretWord)
		appendAll(t, st, ev)
		id := newCandidate(t, st, event.NewUUIDv7(), ev.EventID)
		read, err := st.EventsBySession(ctx, testScope, session)
		if err != nil {
			t.Fatal(err)
		}
		writers := []func() error{
			func() error {
				_, err := st.AcceptCandidate(ctx, testScope, id, domain.FactInput{Statement: "pin " + secretWord, Confidence: .9})
				return err
			},
			func() error {
				_, err := st.ReplaceEpisodes(ctx, testScope, session, domain.BuildEpisodes(testScope, read))
				return err
			},
			func() error {
				_, err := st.PutProfile(ctx, testScope, domain.ProfileInput{Content: []byte("{}"), Rendered: secretWord, SourceEventIDs: []string{ev.EventID}})
				return err
			},
			func() error { _, err := memory.Compact(ctx, st, testScope, session, 1024); return err },
			func() error {
				_, err := st.InsertCandidate(ctx, testScope, domain.CandidateInput{Kind: "fact", DedupeKey: event.NewUUIDv7(),
					Payload: []byte(`{"statement":"` + secretWord + `"}`), SourceEventIDs: []string{ev.EventID}})
				return err
			},
		}
		done := make(chan error)
		for _, write := range writers {
			go func() { done <- write() }()
		}
		if _, err := st.Forget(ctx, testScope, domain.ForgetSelector{EventIDs: []string{ev.EventID}}, false); err != nil {
			t.Error(err)
		}
		for range writers {
			// Losing to the forget is expected; a deadlock is a lock order bug.
			if err := <-done; err != nil && !errors.Is(err, domain.ErrForgottenSource) && !errors.Is(err, domain.ErrNotFound) {
				t.Error(err)
			}
		}
	}
	if got := remains(t, dsn); len(got) != 0 {
		t.Fatalf("still in %v", got)
	}
}

// A skill or procedure written from a turn repeats it. The user's own versions
// go with the turn; what a team shares is not one member's to erase.
func TestForgetErasesTheUsersOwnRegistryRows(t *testing.T) {
	ctx := context.Background()
	st, dsn := newTestStore(t)
	session := newSession(t, st)
	turn := newEvent(session, event.KindTurn, "my pin is "+secretWord)
	appendAll(t, st, turn)
	skill := func(owner domain.Owner, name, content string, sources ...string) string {
		t.Helper()
		curator := testScope
		curator.CanShare = true
		sk, err := st.PutSkill(ctx, curator, domain.SkillInput{Owner: owner, Name: name, Description: "d", WhenToUse: "w",
			Content: content, SourceEventIDs: sources})
		if err != nil {
			t.Fatal(err)
		}
		return sk.ID
	}
	skill(domain.Owner{}, "unlock", "use "+secretWord, turn.EventID)
	next := skill(domain.Owner{}, "unlock", "ask first")
	shared := skill(domain.Owner{Kind: "tenant"}, "handbook", "how we unlock", turn.EventID)
	proc, err := st.PutProcedure(ctx, testScope, domain.ProcedureInput{Name: "unlock", Goal: "g",
		Steps: []string{"type " + secretWord}, SourceEventIDs: []string{turn.EventID}})
	if err != nil {
		t.Fatal(err)
	}
	other, err := st.PutProcedure(ctx, testScope, domain.ProcedureInput{Name: "lock", Goal: "g", Steps: []string{"turn the key"}})
	if err != nil {
		t.Fatal(err)
	}
	execSQL(t, dsn, `INSERT INTO onemem.procedure_runs (id, tenant_id, user_id, procedure_id, session_id, outcome)
		VALUES ($1, $2, $3, $4, $5, $6)`, event.NewUUIDv7(), testScope.TenantID, testScope.UserID, other.ID, session,
		`{"note":"`+secretWord+`"}`)

	res, err := st.Forget(ctx, testScope, domain.ForgetSelector{SessionID: session}, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := remains(t, dsn); len(got) != 0 {
		t.Fatalf("still in %v", got)
	}
	if res.Derived < 2 {
		t.Fatalf("derived = %d, want the skill and the procedure counted", res.Derived)
	}
	for _, id := range []string{next, shared} {
		if _, err := st.SkillByID(ctx, testScope, id); err != nil {
			t.Fatalf("skill %s was lost: %v", id, err)
		}
	}
	if _, err := st.ProcedureByID(ctx, testScope, proc.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("procedure = %v, want ErrNotFound", err)
	}
}
