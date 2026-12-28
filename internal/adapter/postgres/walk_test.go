package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

func linkedFact(t *testing.T, st *Store, source event.Event, subject, predicate, object string) string {
	t.Helper()
	appendAll(t, st, source)
	return acceptFact(t, st, domain.FactInput{
		Statement: subject + " " + predicate + " " + object + ".", Subject: subject, Predicate: predicate, Object: object, Confidence: .9,
	}, source.EventID).FactID
}

func exec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func walk(t *testing.T, st *Store, scope domain.Scope, q domain.WalkQuery) []string {
	t.Helper()
	facts, err := st.WalkFacts(context.Background(), scope, q)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(facts))
	for _, f := range facts {
		out = append(out, fmt.Sprintf("%d %s", f.Step, f.Statement))
	}
	return out
}

func TestWalkFollowsNamesToTheDepthAsked(t *testing.T) {
	st, _ := newTestStore(t)
	session := newSession(t, st)
	note := func() event.Event { return newEvent(session, event.KindNote, "n") }
	linkedFact(t, st, note(), "Atlas", "is owned by", "Lan")
	linkedFact(t, st, note(), "Lan", "works in", "Platform team")
	linkedFact(t, st, note(), "Platform team", "sits in", "Hanoi")
	linkedFact(t, st, note(), "Hanoi", "has", "two offices")

	chain := []string{"1 Atlas is owned by Lan.", "2 Lan works in Platform team.", "3 Platform team sits in Hanoi."}
	for depth := 1; depth <= 3; depth++ {
		if got := walk(t, st, testScope, domain.WalkQuery{About: "who has atlas?", Depth: depth, Limit: 10}); !slices.Equal(got, chain[:depth]) {
			t.Errorf("depth %d = %q", depth, got)
		}
	}
	if got := walk(t, st, testScope, domain.WalkQuery{About: "Atlas", Depth: 99, Limit: 10}); len(got) != domain.MaxWalkDepth {
		t.Errorf("the depth is not bounded: %q", got)
	}
	if got := walk(t, st, testScope, domain.WalkQuery{About: "Atlas", Depth: 3, Limit: 2}); len(got) != 2 {
		t.Errorf("limit 2 = %q", got)
	}
	for _, about := range []string{"zebra", "%", "_", "?!"} {
		if got := walk(t, st, testScope, domain.WalkQuery{About: about, Depth: 3, Limit: 10}); len(got) != 0 {
			t.Errorf("%q leads to %q", about, got)
		}
	}
}

// A fact that the caller may not see must not connect two that they may.
func TestWalkDoesNotCrossAHiddenFact(t *testing.T) {
	ctx := context.Background()
	hide := map[string]func(t *testing.T, st *Store, db *sql.DB, fact string, source event.Event){
		"superseded": func(t *testing.T, _ *Store, db *sql.DB, fact string, _ event.Event) {
			exec(t, db, `UPDATE memory_facts SET valid_to = now() WHERE id = $1`, fact)
		},
		"retracted": func(t *testing.T, _ *Store, db *sql.DB, fact string, _ event.Event) {
			exec(t, db, `UPDATE memory_facts SET tx_to = now() WHERE id = $1`, fact)
		},
		"in another project": func(t *testing.T, _ *Store, db *sql.DB, fact string, _ event.Event) {
			exec(t, db, `UPDATE memory_facts SET scope = 'project', scope_key = $2 WHERE id = $1`, fact, projectB)
		},
		"too uncertain": func(t *testing.T, _ *Store, db *sql.DB, fact string, _ event.Event) {
			exec(t, db, `UPDATE memory_facts SET confidence = .1 WHERE id = $1`, fact)
		},
		"forgotten": func(t *testing.T, st *Store, _ *sql.DB, _ string, source event.Event) {
			if _, err := st.Forget(ctx, testScope, domain.ForgetSelector{EventIDs: []string{source.EventID}}, false); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, apply := range hide {
		t.Run(name, func(t *testing.T) {
			st, dsn := newTestStore(t)
			db := testpg.SQL(t, dsn)
			session := newSession(t, st)
			linkedFact(t, st, newEvent(session, event.KindNote, "a"), "Atlas", "is owned by", "Lan")
			bridge := newEvent(session, event.KindNote, "b")
			fact := linkedFact(t, st, bridge, "Lan", "works in", "Platform team")
			linkedFact(t, st, newEvent(session, event.KindNote, "c"), "Platform team", "sits in", "Hanoi")
			q := domain.WalkQuery{About: "Atlas", Depth: 3, Limit: 10, MinConfidence: .5}
			if got := walk(t, st, inProject(projectA), q); len(got) != 3 {
				t.Fatalf("before: %q", got)
			}
			apply(t, st, db, fact, bridge)
			if got := walk(t, st, inProject(projectA), q); !slices.Equal(got, []string{"1 Atlas is owned by Lan."}) {
				t.Fatalf("after: %q", got)
			}
		})
	}
}

func TestWalkStaysWithOneUserAndTenant(t *testing.T) {
	st, dsn := newTestStore(t)
	db := testpg.SQL(t, dsn)
	const otherUser, otherTenant = "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9caa", "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9cbb"
	exec(t, db, `INSERT INTO users (id, tenant_id, external_ref) VALUES ($1, $2, 'walk-other')`, otherUser, testTenant)
	exec(t, db, `INSERT INTO tenants (id, slug, name) VALUES ($1, 'walk-other', 'Other')`, otherTenant)
	linkedFact(t, st, newEvent(newSession(t, st), event.KindNote, "a"), "Atlas", "is owned by", "Lan")

	for _, scope := range []domain.Scope{{TenantID: testTenant, UserID: otherUser}, {TenantID: otherTenant, UserID: testUser}} {
		if got := walk(t, st, scope, domain.WalkQuery{About: "Atlas", Depth: 3, Limit: 10}); len(got) != 0 {
			t.Errorf("%+v sees %q", scope, got)
		}
	}
}

func TestWalkTellsWhatAFactReplacedAndAnswersForATime(t *testing.T) {
	st, _ := newTestStore(t)
	session := newSession(t, st)
	first := newEvent(session, event.KindNote, "a")
	second := newEvent(session, event.KindNote, "b")
	appendAll(t, st, first, second)
	past := time.Now().Add(-48 * time.Hour)
	acceptFact(t, st, domain.FactInput{Statement: "Atlas deploys to Hue.", Subject: "Atlas", Predicate: "deploys to", Object: "Hue", Confidence: .9, ValidFrom: past}, first.EventID)
	res := acceptFact(t, st, domain.FactInput{Statement: "Atlas deploys to Hanoi.", Subject: "Atlas", Predicate: "deploys to", Object: "Hanoi", Confidence: .9, ValidFrom: past.Add(24 * time.Hour)}, second.EventID)
	if res.Outcome != domain.OutcomeSuperseded {
		t.Fatalf("the new value was stored as %q", res.Outcome)
	}
	facts, err := st.WalkFacts(context.Background(), testScope, domain.WalkQuery{About: "Atlas", Depth: 1, Limit: 10})
	if err != nil || len(facts) != 1 || facts[0].Statement != "Atlas deploys to Hanoi." || facts[0].Replaces != "Atlas deploys to Hue." {
		t.Fatalf("now: %+v, %v", facts, err)
	}
	at := past.Add(time.Hour)
	if got := walk(t, st, testScope, domain.WalkQuery{About: "Atlas", Depth: 1, Limit: 10, ValidAt: &at}); !slices.Equal(got, []string{"1 Atlas deploys to Hue."}) {
		t.Fatalf("then: %q", got)
	}
}

func TestWalkFindsANameAmongManyThatShareItsLetters(t *testing.T) {
	st, dsn := newTestStore(t)
	session := newSession(t, st)
	source := newEvent(session, event.KindNote, "a")
	linkedFact(t, st, source, "Borealis Migration", "is reviewed by", "Lan")
	exec(t, testpg.SQL(t, dsn), `
WITH f AS (INSERT INTO memory_facts (id, tenant_id, user_id, kind, statement, confidence, valid_from)
           SELECT gen_random_uuid(), $1, $2, 'fact', 'a'||n, .9, now() FROM generate_series(1, 700) n RETURNING id, statement),
     e AS (INSERT INTO entities (id, tenant_id, user_id, entity_type, name)
           SELECT gen_random_uuid(), $1, $2, 'thing', statement FROM f RETURNING id, name)
INSERT INTO fact_entities (tenant_id, fact_id, entity_id, role) SELECT $1, f.id, e.id, 'subject' FROM f JOIN e ON e.name = f.statement`, testTenant, testUser)
	for _, about := range []string{"Borealis Migration", "who is a reviewer of Borealis Migration?", "what is a1 and who reviews borealis?"} {
		if got := walk(t, st, testScope, domain.WalkQuery{About: about, Depth: 1, Limit: 50}); len(got) == 0 {
			t.Errorf("%q finds nothing", about)
		}
	}
	if got := walk(t, st, testScope, domain.WalkQuery{About: "who is a reviewer of Borealis Migration?", Depth: 1, Limit: 50}); !slices.Equal(got, []string{"1 Borealis Migration is reviewed by Lan."}) {
		t.Errorf("got %q", got)
	}
}

func TestWalkGoesPastANameWithManyFacts(t *testing.T) {
	st, _ := newTestStore(t)
	session := newSession(t, st)
	note := func() event.Event { return newEvent(session, event.KindNote, "n") }
	linkedFact(t, st, note(), "Atlas", "is owned by", "Lan")
	linkedFact(t, st, note(), "Lan", "works in", "Platform team")
	linkedFact(t, st, note(), "Platform team", "sits in", "Hanoi")
	for i := range 30 {
		linkedFact(t, st, note(), "Atlas", fmt.Sprintf("has part %d", i), fmt.Sprintf("Part%d", i))
	}
	got := walk(t, st, testScope, domain.WalkQuery{About: "Atlas", Depth: 3, Limit: 20})
	if len(got) != 20 {
		t.Errorf("%d facts of 20", len(got))
	}
	for _, want := range []string{"1 Atlas is owned by Lan.", "2 Lan works in Platform team.", "3 Platform team sits in Hanoi."} {
		if !slices.Contains(got, want) {
			t.Errorf("%q is missing from %q", want, got)
		}
	}
}

func TestWalkStartsOnlyAtNamesThatLeadSomewhere(t *testing.T) {
	st, dsn := newTestStore(t)
	session := newSession(t, st)
	linkedFact(t, st, newEvent(session, event.KindNote, "a"), "Atlas Platform", "runs on", "Kubernetes")
	ended := linkedFact(t, st, newEvent(session, event.KindNote, "b"), "Lan", "works on", "Atlas")
	exec(t, testpg.SQL(t, dsn), `UPDATE memory_facts SET valid_to = now() WHERE id = $1`, ended)
	if got := walk(t, st, testScope, domain.WalkQuery{About: "Atlas", Depth: 1, Limit: 10}); !slices.Equal(got, []string{"1 Atlas Platform runs on Kubernetes."}) {
		t.Errorf("got %q", got)
	}
}

// The limit is for the whole walk: statements that each stay below it must not add up.
func TestWalkStopsWhenItsStepsTogetherTakeTooLong(t *testing.T) {
	st, dsn := newTestStore(t)
	session := newSession(t, st)
	note := func() event.Event { return newEvent(session, event.KindNote, "n") }
	linkedFact(t, st, note(), "Atlas", "is owned by", "Lan")
	linkedFact(t, st, note(), "Lan", "works in", "Platform team")
	linkedFact(t, st, note(), "Platform team", "sits in", "Hanoi")
	// Every statement that reads facts is now slow, by about a second.
	exec(t, testpg.SQL(t, dsn), `CREATE POLICY slow_reads ON memory_facts AS RESTRICTIVE FOR SELECT
		USING (pg_sleep(0.2) IS NOT NULL)`)

	started := time.Now()
	_, err := st.WalkFacts(context.Background(), testScope, domain.WalkQuery{About: "Atlas", Depth: 3, Limit: 10})
	if !errors.Is(err, domain.ErrTooSlow) {
		t.Errorf("after %v: %v, want %v", time.Since(started), err, domain.ErrTooSlow)
	}
	if took := time.Since(started); took > 4*time.Second {
		t.Errorf("the walk held its connection for %v", took)
	}
}
