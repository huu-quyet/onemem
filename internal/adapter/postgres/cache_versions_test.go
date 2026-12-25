package postgres

import (
	"context"
	"testing"

	"github.com/huu-quyet/onemem/internal/domain/event"
)

// A turn adds no fact, so only the journal position tells a cached recall that
// it is out of date.
func TestATurnMovesTheJournalVersion(t *testing.T) {
	ctx := context.Background()
	st, _ := newTestStore(t)
	session := newSession(t, st)
	before, err := st.CacheVersions(ctx, testScope)
	if err != nil {
		t.Fatal(err)
	}
	appendAll(t, st, newEvent(session, event.KindTurn, "the tea is in the left cupboard"))
	after, err := st.CacheVersions(ctx, testScope)
	if err != nil {
		t.Fatal(err)
	}
	if after.Journal <= before.Journal || after.Hot != before.Hot || after.Cold != before.Cold {
		t.Fatalf("before %+v, after %+v", before, after)
	}
}
