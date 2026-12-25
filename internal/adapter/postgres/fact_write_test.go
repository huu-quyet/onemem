package postgres

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
)

func saidAt(ev event.Event, at time.Time) event.Event {
	ev.Ts = at.UTC().Format(time.RFC3339Nano)
	return ev
}

func residence(city string) domain.FactInput {
	return domain.FactInput{Statement: "Lan lives in " + city, Subject: "Lan", Predicate: "lives in", Object: city, Confidence: .9}
}

// said stores one turn from days ago and accepts a fact that cites it.
func said(t *testing.T, st *Store, session string, daysAgo int, in domain.FactInput) domain.ConsolidationResult {
	t.Helper()
	ev := saidAt(newEvent(session, event.KindTurn, in.Statement), time.Now().AddDate(0, 0, -daysAgo))
	appendAll(t, st, ev)
	return acceptFact(t, st, in, ev.EventID)
}

func livesAt(t *testing.T, st *Store, daysAgo int) []string {
	t.Helper()
	q := domain.Query{Text: "lives"}
	if daysAgo > 0 {
		at := time.Now().AddDate(0, 0, -daysAgo)
		q.ValidAt = &at
	}
	var out []string
	for _, h := range recallFacts(t, st, testScope, q) {
		out = append(out, h.Statement)
	}
	return out
}

func TestFactHistoryFollowsTheEvidence(t *testing.T) {
	for name, order := range map[string][]int{
		"in order": {30, 20, 10}, "newest first": {10, 20, 30}, "middle last": {10, 30, 20}, "middle first": {20, 30, 10},
	} {
		t.Run(name, func(t *testing.T) {
			st, _ := newTestStore(t)
			session := newSession(t, st)
			city := map[int]string{30: "Hanoi", 20: "Hue", 10: "Saigon"}
			for _, days := range order {
				said(t, st, session, days, residence(city[days]))
			}
			for days, want := range map[int]string{25: "Hanoi", 15: "Hue", 5: "Saigon", 0: "Saigon"} {
				if got := livesAt(t, st, days); !slices.Equal(got, []string{"Lan lives in " + want}) {
					t.Errorf("%d days ago = %q, want %s", days, got, want)
				}
			}
			if got := livesAt(t, st, 40); len(got) != 0 {
				t.Errorf("before any evidence = %q", got)
			}
		})
	}
}

func TestTwoValuesInOneInstant(t *testing.T) {
	st, _ := newTestStore(t)
	session, at := newSession(t, st), time.Now().Add(-time.Hour)
	for _, city := range []string{"Hanoi", "Hue"} {
		ev := saidAt(newEvent(session, event.KindTurn, city), at)
		appendAll(t, st, ev)
		acceptFact(t, st, residence(city), ev.EventID)
	}
	if got := livesAt(t, st, 0); !slices.Equal(got, []string{"Lan lives in Hue"}) {
		t.Fatalf("current = %q", got)
	}
}

func TestFutureEvidenceStartsNow(t *testing.T) {
	st, _ := newTestStore(t)
	said(t, st, newSession(t, st), -30, residence("Hue"))
	hits := recallFacts(t, st, testScope, domain.Query{Text: "lives"})
	if len(hits) != 1 || hits[0].ValidFrom.After(time.Now().Add(time.Minute)) {
		t.Fatalf("hits = %+v", hits)
	}
}

func TestPreferencesStandTogether(t *testing.T) {
	st, _ := newTestStore(t)
	session := newSession(t, st)
	for i, what := range []string{"tea", "coffee"} {
		said(t, st, session, 2-i, domain.FactInput{Statement: "I like " + what, Kind: "preference",
			Subject: "user", Predicate: "preference", Object: what, Confidence: .9})
	}
	if hits := recallFacts(t, st, testScope, domain.Query{Text: "like"}); len(hits) != 2 {
		t.Fatalf("hits = %+v, want both preferences", hits)
	}
}

func TestReplacedFactReturnsOnNewEvidenceOnly(t *testing.T) {
	st, _ := newTestStore(t)
	ctx := context.Background()
	session := newSession(t, st)
	propose := func(ev event.Event, city string) (bool, error) {
		return st.InsertCandidate(ctx, testScope, domain.CandidateInput{Kind: "fact", DedupeKey: city, Confidence: .9,
			SourceEventIDs: []string{ev.EventID}})
	}
	accept := func(city string) {
		t.Helper()
		list, err := st.Candidates(ctx, testScope, "pending", 10)
		if err != nil || len(list) != 1 {
			t.Fatalf("pending = %d, %v", len(list), err)
		}
		if _, err := st.AcceptCandidate(ctx, testScope, list[0].ID, residence(city)); err != nil {
			t.Fatal(err)
		}
	}
	turns := map[string]event.Event{}
	for i, city := range []string{"Hanoi", "Hue"} {
		ev := saidAt(newEvent(session, event.KindTurn, city), time.Now().AddDate(0, 0, -20+i))
		appendAll(t, st, ev)
		turns[city] = ev
		if ok, err := propose(ev, city); !ok || err != nil {
			t.Fatal(ok, err)
		}
		accept(city)
	}
	if again, err := propose(turns["Hanoi"], "Hanoi"); again || err != nil {
		t.Fatalf("a retried window proposed the old statement again: %v, %v", again, err)
	}
	back := saidAt(newEvent(session, event.KindTurn, "back in Hanoi"), time.Now().AddDate(0, 0, -1))
	appendAll(t, st, back)
	if ok, err := propose(back, "Hanoi"); !ok || err != nil {
		t.Fatalf("new evidence was not proposed: %v, %v", ok, err)
	}
	accept("Hanoi")
	if got := livesAt(t, st, 0); !slices.Equal(got, []string{"Lan lives in Hanoi"}) {
		t.Fatalf("current = %q", got)
	}
	if got := livesAt(t, st, 10); !slices.Equal(got, []string{"Lan lives in Hue"}) {
		t.Fatalf("10 days ago = %q", got)
	}
}

func TestPendingProposalCollectsSources(t *testing.T) {
	st, _ := newTestStore(t)
	ctx := context.Background()
	session := newSession(t, st)
	a, b := newEvent(session, event.KindTurn, "x"), newEvent(session, event.KindTurn, "y")
	appendAll(t, st, a, b)
	id := newCandidate(t, st, "k", a.EventID)
	if ok, err := st.InsertCandidate(ctx, testScope, domain.CandidateInput{Kind: "fact", DedupeKey: "k", SourceEventIDs: []string{b.EventID}}); ok || err != nil {
		t.Fatal(ok, err)
	}
	c, err := st.CandidateByID(ctx, testScope, id)
	if err != nil || len(c.SourceEventIDs) != 2 {
		t.Fatalf("sources = %v, %v", c.SourceEventIDs, err)
	}
	if err := st.RejectCandidate(ctx, testScope, id, "no"); err != nil {
		t.Fatal(err)
	}
	fresh := newEvent(session, event.KindTurn, "z")
	appendAll(t, st, fresh)
	if ok, err := st.InsertCandidate(ctx, testScope, domain.CandidateInput{Kind: "fact", DedupeKey: "k", SourceEventIDs: []string{fresh.EventID}}); ok || err != nil {
		t.Fatalf("a rejected statement was proposed again: %v, %v", ok, err)
	}
}

func TestLexicalRecallOrdersByRank(t *testing.T) {
	st, _ := newTestStore(t)
	acceptFact(t, st, domain.FactInput{Statement: "kestrel kestrel kestrel", Confidence: .5})
	acceptFact(t, st, domain.FactInput{Statement: "one two three four five six seven eight nine ten kestrel", Confidence: .9})
	hits := recallFacts(t, st, testScope, domain.Query{Text: "kestrel"})
	if len(hits) != 2 || hits[0].Score < hits[1].Score {
		t.Fatalf("hits = %+v, want the best match first", hits)
	}
}

func TestNoteTagsReachRecall(t *testing.T) {
	st, _ := newTestStore(t)
	session := newSession(t, st)
	for _, tags := range [][]string{{"db"}, {"db", "prod"}} {
		ev := newEvent(session, event.KindNote, "kestrel uses port 5432")
		ev.Note = &event.Note{Tags: tags}
		appendAll(t, st, ev)
	}
	hits := recallFacts(t, st, testScope, domain.Query{Text: "kestrel"})
	if len(hits) != 1 || !slices.Equal(hits[0].Tags, []string{"db", "prod"}) {
		t.Fatalf("hits = %+v", hits)
	}
}

func TestForgottenSourceSettlesTheCandidate(t *testing.T) {
	st, dsn := newTestStore(t)
	ctx := context.Background()
	ev := newEvent(newSession(t, st), event.KindTurn, "x")
	appendAll(t, st, ev)
	id := newCandidate(t, st, "k", ev.EventID)
	// Only the redaction, as if the forget had missed the candidate.
	execSQL(t, dsn, `UPDATE onemem.events SET content = '[REDACTED]' WHERE id = $1`, ev.EventID)
	if _, err := st.AcceptCandidate(ctx, testScope, id, domain.FactInput{Statement: "x"}); !errors.Is(err, domain.ErrForgottenSource) {
		t.Fatalf("err = %v", err)
	}
	if c, err := st.CandidateByID(ctx, testScope, id); err != nil || c.Status != "rejected" {
		t.Fatalf("status = %q, %v", c.Status, err)
	}
}
