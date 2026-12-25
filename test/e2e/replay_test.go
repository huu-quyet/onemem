package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// TestReplayFixtures replays the documented Claude Code session (fixtures seq
// 0..8) and proves idempotent replay plus ordered storage.
func TestReplayFixtures(t *testing.T) {
	ctx := context.Background()
	path := testpg.DSN(t)
	st, err := postgres.Open(ctx, path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(st.Close)
	a, err := auth.Embedded(ctx, st, "local", "local")
	if err != nil {
		t.Fatalf("auth: %v", err)
	}
	cfg := config.Config{AuthMode: config.ModeEmbedded, DBURL: path, DataDir: t.TempDir()}
	h := newHarness(t, cfg, st, a, "")

	evs := claudeFixtures(t)
	sort.Slice(evs, func(i, j int) bool {
		var a, b event.Event
		_ = json.Unmarshal(evs[i], &a)
		_ = json.Unmarshal(evs[j], &b)
		return a.Seq != nil && b.Seq != nil && *a.Seq < *b.Seq
	})

	status, r := h.postEventsRaw(evs)
	mustStatus(t, status, 200, "first replay")
	mustAccepted(t, r, len(evs))

	status, r = h.postEventsRaw(evs)
	mustStatus(t, status, 200, "second replay")
	if len(r.Duplicates) != len(evs) || len(r.Accepted) != 0 {
		t.Fatalf("duplicates=%d accepted=%d", len(r.Duplicates), len(r.Accepted))
	}

	var start event.Event
	_ = json.Unmarshal(evs[0], &start)
	sessions, err := st.SearchSessions(ctx, domain.Scope{TenantID: start.TenantID, UserID: start.UserID},
		domain.SessionQuery{AgentID: "claude-code", HostSessionID: start.Provenance.HostSessionID})
	if err != nil {
		t.Fatalf("sessions: %v", err)
	}
	if len(sessions) != 1 || sessions[0].LastSeq != 8 {
		t.Fatalf("sessions = %+v", sessions)
	}

	stored, err := st.EventsBySession(ctx, domain.Scope{TenantID: start.TenantID, UserID: start.UserID}, start.SessionID)
	if err != nil {
		t.Fatalf("events: %v", err)
	}
	if len(stored) != len(evs) {
		t.Fatalf("stored %d events, want %d", len(stored), len(evs))
	}
	for i := range stored {
		if stored[i].Seq == nil || *stored[i].Seq != int64(i) {
			t.Fatalf("event %d seq = %v", i, stored[i].Seq)
		}
		// The hub marks replayed transcripts so projections can tell them apart.
		if got := string(stored[i].Extra["host.replay"]); got != "true" {
			t.Fatalf("event %d host.replay = %q, want true", i, got)
		}
	}

	status, _ = h.do(http.MethodGet, "/readyz", nil)
	mustStatus(t, status, 200, "readyz")
}

func claudeFixtures(t *testing.T) [][]byte {
	t.Helper()
	dir := fixturesDir(t)
	var sessionID string
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("fixtures: %v", err)
	}
	var out [][]byte
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		var ev event.Event
		if err := json.Unmarshal(raw, &ev); err != nil {
			t.Fatalf("parse %s: %v", e.Name(), err)
		}
		if ev.Kind == event.KindSessionStart {
			sessionID = ev.SessionID
		}
	}
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		var ev event.Event
		if err := json.Unmarshal(raw, &ev); err != nil {
			t.Fatalf("parse %s: %v", e.Name(), err)
		}
		if ev.SessionID == sessionID {
			out = append(out, raw)
		}
	}
	return out
}
