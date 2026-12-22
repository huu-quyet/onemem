package httpserver

import (
	"context"
	"net/http"
	"testing"

	"github.com/huu-quyet/onemem/internal/adapter/cache"
	"github.com/huu-quyet/onemem/internal/adapter/stats"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// `onemem stats` reads the same database the server writes; counters must match
// what the API accepted, and a finished consolidation job moves the backlog.
func TestStatsReflectsIngestedSession(t *testing.T) {
	ts, dbPath := newTestServerAt(t, cache.NewNop(), 0)
	if resp, out := postEventsJSON(t, ts, eventsBody(t, claudeFixtures(t))); resp.StatusCode != http.StatusOK {
		t.Fatalf("write status %d: %v", resp.StatusCode, out)
	}

	ctx := context.Background()
	s, err := stats.Postgres(ctx, dbPath, "local")
	if err != nil {
		t.Fatal(err)
	}
	if s.Sessions != 1 || s.Events != 9 {
		t.Fatalf("sessions/events = %d/%d, want 1/9: %+v", s.Sessions, s.Events, s)
	}
	if s.Facts == 0 {
		t.Fatalf("note events must have produced facts: %+v", s)
	}
	if s.OldestUnprocessedEvent == nil {
		t.Fatalf("no finished job: every event is unprocessed: %+v", s)
	}

	db := testpg.SQL(t, dbPath)
	var tenantID string
	if err := db.QueryRow(`SELECT id FROM tenants LIMIT 1`).Scan(&tenantID); err != nil {
		t.Fatal(err)
	}
	var userID string
	if err := db.QueryRow(`SELECT id FROM users WHERE tenant_id = $1 LIMIT 1`, tenantID).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO consolidation_jobs (id, tenant_id, user_id, trigger, status, window_end)
		VALUES ('00000000-0000-7000-8000-0000000000a1', $1, $2, 'manual', 'done', '2999-01-01T00:00:00Z')`, tenantID, userID); err != nil {
		t.Fatal(err)
	}
	s, err = stats.Postgres(ctx, dbPath, "local")
	if err != nil {
		t.Fatal(err)
	}
	if s.OldestUnprocessedEvent != nil {
		t.Fatalf("a job covering every event leaves none unprocessed: %+v", s)
	}
}
