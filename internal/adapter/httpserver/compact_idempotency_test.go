package httpserver

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/huu-quyet/onemem/internal/adapter/cache"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// TestCompactReplaysUnderOneIdempotencyKey proves that a retried compaction
// neither re-summarises nor allocates a second generation, and that two
// concurrent compactions cannot collide on the same generation number.
func TestCompactReplaysUnderOneIdempotencyKey(t *testing.T) {
	ts, dbPath := newTestServerAt(t, cache.NewNop(), 0)
	seedCompactionSession(t, ts)

	db := testpg.SQL(t, dbPath)
	base := countPostGenerations(t, db)

	body, err := json.Marshal(map[string]any{"session_id": claudeSession, "target_tokens": 2000})
	if err != nil {
		t.Fatal(err)
	}
	const key = "compact-replay-1"

	first := postCompact(t, ts, body, key)
	if got := int(first["generation"].(float64)); got != 1 {
		t.Fatalf("first compact generation = %d, want 1", got)
	}
	second := postCompact(t, ts, body, key)
	if got := int(second["generation"].(float64)); got != 1 {
		t.Fatalf("replayed compact generation = %d, want 1", got)
	}
	if got := countPostGenerations(t, db); got != base+1 {
		t.Fatalf("post events after replay = %d, want %d", got, base+1)
	}

	var wg sync.WaitGroup
	gens := make([]int, 2)
	for i := range gens {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			out := postCompact(t, ts, body, "compact-race")
			gens[i] = int(out["generation"].(float64))
		}(i)
	}
	wg.Wait()

	seen := postGenerations(t, db)
	for g, n := range seen {
		if n > 1 {
			t.Fatalf("generation %d was written %d times", g, n)
		}
	}
	// Both may run, or the later one replays the stored answer of the first.
	want := base + 3
	if gens[0] == gens[1] {
		want = base + 2
	}
	if got := countPostGenerations(t, db); got != want {
		t.Fatalf("post events after the race = %d, want %d for generations %v", got, want, gens)
	}
	for _, g := range gens {
		if g < 1 {
			t.Fatalf("concurrent compact generation = %d", g)
		}
	}
}

func seedCompactionSession(t *testing.T, ts *httptest.Server) {
	t.Helper()
	evs := claudeFixtures(t)
	raw := make([]json.RawMessage, len(evs))
	for i := range evs {
		raw[i] = evs[i].raw
	}
	resp, out := postEventsJSON(t, ts, map[string]any{"events": raw})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("seed events: %d %v", resp.StatusCode, out)
	}
}

func countPostGenerations(t *testing.T, db *sql.DB) int {
	t.Helper()
	n := 0
	for range postGenerations(t, db) {
		n++
	}
	return n
}

// postGenerations maps every recorded generation to how many post events carry
// it. A generation that appears twice would mean two compactions claimed it.
func postGenerations(t *testing.T, db *sql.DB) map[int]int {
	t.Helper()
	rows, err := db.Query(`SELECT (compaction->>'generation')::int
		FROM events WHERE kind = 'compaction' AND compaction->>'phase' = 'post'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[int]int{}
	for rows.Next() {
		var g sql.NullInt64
		if err := rows.Scan(&g); err != nil {
			t.Fatal(err)
		}
		if g.Valid {
			out[int(g.Int64)]++
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func postCompact(t *testing.T, ts *httptest.Server, body []byte, key string) map[string]any {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/v1/compact", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("compact: %d %s", resp.StatusCode, raw)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("compact decode: %v (%s)", err, raw)
	}
	return out
}
