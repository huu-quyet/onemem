package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// TestEmbedded covers the single-identity mode end to end: event ingestion, recall with provenance, compact, restart and forget.
func TestEmbedded(t *testing.T) {
	ctx := context.Background()
	path := testpg.DSN(t)
	cfg := config.Config{AuthMode: config.ModeEmbedded, DBURL: path, DataDir: t.TempDir()}

	st, err := postgres.Open(ctx, path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	a, err := auth.Embedded(ctx, st, "local", "local")
	if err != nil {
		t.Fatalf("auth: %v", err)
	}
	h := newHarness(t, cfg, st, a, "")

	s := newSession(auth.SeedTenantID, auth.SeedUserID, "claude-code")
	status, r := h.postEvents(startEvent(s, "startup"))
	mustStatus(t, status, 200, "session_start")
	mustAccepted(t, r, 1)

	var evs []event.Event
	for i := 0; i < 5; i++ {
		evs = append(evs, turnEvent(s, event.RoleUser, "user question "+string(rune('A'+i))))
		evs = append(evs, turnEvent(s, event.RoleAssistant, "assistant answer "+string(rune('A'+i))))
	}
	evs = append(evs, noteEvent(s, "Deploy OneMem with PostgreSQL 16 and pgvector for recall."))
	status, r = h.postEvents(evs...)
	mustStatus(t, status, 200, "turns")
	mustAccepted(t, r, len(evs))

	status, rec := h.recall("PostgreSQL")
	mustStatus(t, status, 200, "recall")
	if len(rec.Items) == 0 {
		t.Fatalf("recall returned no items")
	}
	found := false
	for _, it := range rec.Items {
		if len(it.Provenance.EventIDs) == 0 {
			t.Fatalf("item %s missing provenance", it.ID)
		}
		if it.Content == "Deploy OneMem with PostgreSQL 16 and pgvector for recall." {
			found = true
		}
	}
	if !found {
		t.Fatalf("note fact not recalled: %+v", rec.Items)
	}

	// A natural-language question contains words the fact does not, so the
	// first all-terms match fails and the retriever falls back to any-term.
	status, rec = h.recall("How do I deploy OneMem to production?")
	mustStatus(t, status, 200, "natural-language recall")
	if len(rec.Items) == 0 {
		t.Fatalf("natural-language recall returned no items")
	}
	// Stopword-only input yields no searchable terms and no items.
	status, rec = h.recall("how do I do it")
	mustStatus(t, status, 200, "stopword-only recall")
	if len(rec.Items) != 0 {
		t.Fatalf("stopword-only query returned items: %+v", rec.Items)
	}
	if len(rec.Context.Blocks) == 0 || rec.Context.Blocks[len(rec.Context.Blocks)-1].ID != "facts" {
		t.Fatalf("blocks = %+v", rec.Context.Blocks)
	}

	status, body := h.do(http.MethodPost, "/v1/compact", map[string]any{
		"session_id": s.id, "target_tokens": 2000,
	})
	mustStatus(t, status, 200, "compact")
	var comp struct {
		Generation int `json:"generation"`
	}
	_ = json.Unmarshal(body, &comp)
	if comp.Generation != 1 {
		t.Fatalf("generation = %d", comp.Generation)
	}

	// Restart: close and reopen the same file.
	h.traces.Flush(ctx)
	st.Close()
	st2, err := postgres.Open(ctx, path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer st2.Close()
	a2, err := auth.Embedded(ctx, st2, "local", "local")
	if err != nil {
		t.Fatalf("auth2: %v", err)
	}
	h2 := newHarness(t, cfg, st2, a2, "")
	status, rec = h2.recall("PostgreSQL")
	mustStatus(t, status, 200, "recall after restart")
	if len(rec.Items) == 0 {
		t.Fatalf("fact lost after restart")
	}

	status, body = h2.do(http.MethodPost, "/v1/forget", map[string]any{
		"selector": map[string]any{"session_id": s.id},
		"reason":   "e2e",
	})
	mustStatus(t, status, 200, "forget")
	var forget struct {
		Tombstones  int `json:"tombstones"`
		FactsClosed int `json:"facts_closed"`
	}
	_ = json.Unmarshal(body, &forget)
	if forget.FactsClosed != 1 {
		t.Fatalf("facts_closed = %d", forget.FactsClosed)
	}
	status, rec = h2.recall("PostgreSQL")
	mustStatus(t, status, 200, "recall after forget")
	if len(rec.Items) != 0 {
		t.Fatalf("facts survived forget: %+v", rec.Items)
	}

	// Health endpoints are open and DB is reachable.
	status, _ = h2.do(http.MethodGet, "/readyz", nil)
	mustStatus(t, status, 200, "readyz")
}
