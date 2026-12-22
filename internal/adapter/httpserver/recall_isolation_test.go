package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/cache"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// switchAuth returns whatever principal the test currently wants, which lets one
// server answer as two different users without minting tokens.
type switchAuth struct{ principal auth.Principal }

func (a *switchAuth) Authenticate(context.Context, *http.Request) (auth.Principal, error) {
	return a.principal, nil
}

func TestRecallNeverServesAnotherUsersCacheEntry(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := testpg.DSN(t)
	st, err := postgres.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()

	// The seeded tenant row exists; add a second user beside the seeded one.
	otherUser := uuid.Must(uuid.NewV7()).String()
	db := testpg.SQL(t, dbPath)
	if _, err := db.Exec(`INSERT INTO users (id, tenant_id, external_ref, display_name) VALUES ($1,$2,$3,$4)`,
		otherUser, auth.SeedTenantID, "other", "Other"); err != nil {
		t.Fatalf("seed second user: %v", err)
	}
	db.Close()

	pol := policy.Default()
	pv, err := policy.Version(pol)
	if err != nil {
		t.Fatal(err)
	}
	authenticator := &switchAuth{principal: auth.Principal{
		TenantID: auth.SeedTenantID, UserID: auth.SeedUserID, AgentID: "claude-code",
		Scopes: []string{"memory.read", "memory.write", "memory.forget"}, Mode: config.ModeEmbedded,
	}}
	srv := New(config.Config{AuthMode: config.ModeEmbedded, DBURL: dbPath, DataDir: dir, MaxBodyBytes: 8 << 20},
		st, pol, pv, authenticator, "test").WithCache(cache.NewLRU(128))
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	const marker = "ORCHID-PRIVATE-424242"
	ownerScope := domain.Scope{TenantID: auth.SeedTenantID, UserID: auth.SeedUserID, AgentID: "claude-code"}
	sessionID := uuid.Must(uuid.NewV7()).String()
	hostID := "host-" + sessionID
	content := marker + " only the owner may recall this"
	evs := []event.Event{
		{
			SchemaVersion: 1, EventID: uuid.Must(uuid.NewV7()).String(),
			TenantID: auth.SeedTenantID, UserID: auth.SeedUserID, AgentID: "claude-code",
			SessionID: sessionID, BranchID: uuid.Nil.String(), Seq: seqPtr(1),
			Ts: time.Now().UTC().Format(time.RFC3339Nano), Kind: event.KindSessionStart,
			Session:    &event.Session{Source: "startup"},
			Provenance: event.Provenance{Adapter: "claude-code/hook", HostSessionID: hostID},
		},
		{
			SchemaVersion: 1, EventID: uuid.Must(uuid.NewV7()).String(),
			TenantID: auth.SeedTenantID, UserID: auth.SeedUserID, AgentID: "claude-code",
			SessionID: sessionID, BranchID: uuid.Nil.String(), Seq: seqPtr(2),
			Ts: time.Now().UTC().Format(time.RFC3339Nano), Kind: event.KindTurn, Role: event.RoleUser,
			Content:    &content,
			Provenance: event.Provenance{Adapter: "claude-code/hook", HostSessionID: hostID},
		},
	}
	if _, err := st.AppendEvents(ctx, ownerScope, evs, true); err != nil {
		t.Fatalf("append: %v", err)
	}

	for i := 0; i < 3; i++ {
		if got := recallStatus(t, ts, marker); got != "miss" && got != "hit" {
			t.Fatalf("owner recall %d: %q", i, got)
		}
	}

	// The second user asks the same question. A cache hit here would leak the
	// owner's journal, so every answer must be computed for that user.
	authenticator.principal = auth.Principal{
		TenantID: auth.SeedTenantID, UserID: otherUser, AgentID: "claude-code",
		Scopes: []string{"memory.read", "memory.write", "memory.forget"}, Mode: config.ModeEmbedded,
	}
	for i := 0; i < 3; i++ {
		out := recallAs(t, ts, marker)
		if i == 0 && out.c3 != "miss" {
			t.Fatalf("first cross-user recall: c3 = %q, want miss", out.c3)
		}
		if containsMarker(out.texts, marker) {
			t.Fatalf("cross-user recall %d leaked the owner's content", i)
		}
	}
}

type recallOutcome struct {
	c3    string
	texts []string
}

func recallStatus(t *testing.T, ts *httptest.Server, marker string) string {
	t.Helper()
	return recallAs(t, ts, marker).c3
}

func recallAs(t *testing.T, ts *httptest.Server, marker string) recallOutcome {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"query": marker, "budget_tokens": 4000, "include_context": true})
	resp, err := http.Post(ts.URL+"/v1/recall", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Items   []map[string]any `json:"items"`
		Context struct {
			Rendered string `json:"rendered"`
		} `json:"context"`
		Cache struct {
			C3 string `json:"c3"`
		} `json:"cache"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("recall: %d", resp.StatusCode)
	}
	texts := []string{out.Context.Rendered}
	for _, it := range out.Items {
		if s, ok := it["content"].(string); ok {
			texts = append(texts, s)
		}
	}
	return recallOutcome{c3: out.Cache.C3, texts: texts}
}
