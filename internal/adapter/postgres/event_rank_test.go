package postgres

import (
	"context"
	"strings"
	"testing"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
)

// Without fixed statistics the weights were recomputed for every row: 20 s on a
// table that grew since its last ANALYZE.
func TestRankedEventsComputesWeightsOnce(t *testing.T) {
	if got := strings.Count(rankedEvents(3), "AS MATERIALIZED"); got != 2 {
		t.Errorf("materialized parts = %d, want 2", got)
	}
}

// The word that tells the turns apart decides, not the one they all share, and a
// long turn does not win by repeating words.
func TestEventsRankByRareTermsAndLength(t *testing.T) {
	st, _ := newTestStore(t)
	session := newSession(t, st)
	rare := newEvent(session, event.KindTurn, "the deploy key was rotated by caroline")
	long := newEvent(session, event.KindTurn, "caroline "+strings.Repeat("deploy deploy filler words that say nothing useful ", 40))
	appendAll(t, st, rare, long)
	for range 8 {
		appendAll(t, st, newEvent(session, event.KindTurn, "deploy deploy deploy went fine"))
	}
	hits, err := st.RecallEvents(context.Background(), testScope, domain.Query{Text: "deploy caroline", Any: true, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 10 || hits[0].ID != rare.EventID || hits[1].ID != long.EventID {
		t.Fatalf("order: %+v", hits)
	}
	if hits[0].Score <= hits[1].Score || hits[9].Score <= 0 {
		t.Errorf("scores: first %v, second %v, last %v", hits[0].Score, hits[1].Score, hits[9].Score)
	}
}
