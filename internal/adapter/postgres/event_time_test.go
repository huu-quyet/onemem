package postgres

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
)

// A client queue delivers late. What it recorded holds from the time it happened,
// or recall at a past instant and the order of decisions follow the network.
func TestDecisionsAndLessonsKeepTheirEventTime(t *testing.T) {
	ctx := context.Background()
	st, _ := newTestStore(t)
	session := newSession(t, st)
	now := time.Now().UTC()
	at := func(ago time.Duration, text, supersedes string) event.Event {
		ev := saidAt(newEvent(session, event.KindDecision, text), now.Add(-ago))
		ev.Decision = &event.Decision{Status: domain.DecisionAccepted, SupersedesEventID: supersedes}
		ev.Extra = map[string]json.RawMessage{"x-exp.lesson": json.RawMessage(`{"mistake":"queue guess","guard":"measure"}`)}
		return ev
	}
	first := at(5*time.Hour, "queue is rabbit", "")
	second := at(3*time.Hour, "queue is kafka", first.EventID)
	ahead := at(-time.Hour, "clock runs ahead", "")
	appendAll(t, st, first)
	appendAll(t, st, second, ahead)

	recall := func(ago time.Duration) string {
		t.Helper()
		when := now.Add(-ago)
		hits, err := st.RecallDecisions(ctx, testScope, domain.Query{Text: "queue", Limit: 5, ValidAt: &when})
		if err != nil {
			t.Fatal(err)
		}
		if len(hits) != 1 {
			return ""
		}
		return hits[0].Statement
	}
	for ago, want := range map[time.Duration]string{6 * time.Hour: "", 4 * time.Hour: "queue is rabbit", 2 * time.Hour: "queue is kafka"} {
		if got := recall(ago); got != want {
			t.Errorf("%v ago: %q, want %q", ago, got, want)
		}
	}
	hits, err := st.RecallDecisions(ctx, testScope, domain.Query{Text: "clock", Limit: 5})
	if err != nil || len(hits) != 1 {
		t.Errorf("a decision from a fast clock is hidden: %v, %v", hits, err)
	}
	when := now.Add(-4 * time.Hour)
	lessons, err := st.RecallLessons(ctx, testScope, domain.Query{Text: "queue", Limit: 5, ValidAt: &when})
	if err != nil || len(lessons) != 1 {
		t.Errorf("lessons four hours ago: %d, %v, want 1", len(lessons), err)
	}
}
