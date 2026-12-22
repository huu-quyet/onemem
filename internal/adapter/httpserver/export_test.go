package httpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// exportFixture starts a server with two users in one tenant and one session
// per user, each holding a distinct marker string.
func exportFixture(t *testing.T) (*httptest.Server, *switchAuth, string, string, string) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := testpg.DSN(t)
	st, err := postgres.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	otherUser := uuid.Must(uuid.NewV7()).String()
	db := testpg.SQL(t, dbPath)
	if _, err := db.Exec(`INSERT INTO users (id, tenant_id, external_ref, display_name) VALUES ($1,$2,$3,$4)`,
		otherUser, auth.SeedTenantID, "other", "Other"); err != nil {
		t.Fatalf("seed second user: %v", err)
	}
	db.Close()

	const ownerMarker = "OWNER-EXPORT-111"
	const otherMarker = "OTHER-EXPORT-222"
	seed := func(userID, agent, marker string) {
		t.Helper()
		sessionID := uuid.Must(uuid.NewV7()).String()
		scope := domain.Scope{TenantID: auth.SeedTenantID, UserID: userID, AgentID: agent}
		content := marker + " fact for the export test"
		evs := []event.Event{
			{
				SchemaVersion: 1, EventID: uuid.Must(uuid.NewV7()).String(),
				TenantID: auth.SeedTenantID, UserID: userID, AgentID: agent,
				SessionID: sessionID, BranchID: uuid.Nil.String(),
				Ts: time.Now().UTC().Format(time.RFC3339Nano), Kind: event.KindSessionStart,
				Session: &event.Session{Source: "startup"},
			},
			{
				SchemaVersion: 1, EventID: uuid.Must(uuid.NewV7()).String(),
				TenantID: auth.SeedTenantID, UserID: userID, AgentID: agent,
				SessionID: sessionID, BranchID: uuid.Nil.String(),
				Ts: time.Now().UTC().Format(time.RFC3339Nano), Kind: event.KindNote,
				Content: &content, Note: &event.Note{Tags: []string{"export"}},
			},
		}
		if _, err := st.AppendEvents(ctx, scope, evs, false); err != nil {
			t.Fatalf("append events for %s: %v", agent, err)
		}
	}
	seed(auth.SeedUserID, "claude-code", ownerMarker)
	seed(otherUser, "codex", otherMarker)

	pol := policy.Default()
	pv, err := policy.Version(pol)
	if err != nil {
		t.Fatal(err)
	}
	authenticator := &switchAuth{principal: auth.Principal{
		TenantID: auth.SeedTenantID, UserID: auth.SeedUserID, AgentID: "",
		Scopes: []string{"memory.read", "memory.write", "memory.forget"}, Mode: config.ModeEmbedded,
	}}
	srv := New(config.Config{AuthMode: config.ModeEmbedded, DBURL: dbPath, DataDir: dir, MaxBodyBytes: 8 << 20},
		st, pol, pv, authenticator, "test")
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, authenticator, ownerMarker, otherMarker, otherUser
}

func TestExportOmitsAnotherUsersMemory(t *testing.T) {
	ts, _, ownerMarker, otherMarker, otherUser := exportFixture(t)

	resp, err := http.Get(ts.URL + "/v1/export")
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("content type = %q", ct)
	}
	var body strings.Builder
	buf := make([]byte, 32<<10)
	for {
		n, err := resp.Body.Read(buf)
		body.Write(buf[:n])
		if err != nil {
			break
		}
	}
	raw := body.String()
	if !strings.Contains(raw, ownerMarker) {
		t.Fatalf("owner marker missing from export")
	}
	if strings.Contains(raw, otherMarker) {
		t.Fatalf("export leaked another user's memory: %s", raw)
	}
	if strings.Contains(raw, otherUser) {
		t.Fatalf("export leaked another user's id")
	}

	var bundle struct {
		TenantID string `json:"tenant_id"`
		UserID   string `json:"user_id"`
		Sessions []struct {
			ID     string `json:"id"`
			Events []any  `json:"events"`
		} `json:"sessions"`
		Facts []struct {
			Statement string `json:"statement"`
		} `json:"facts"`
	}
	if err := json.Unmarshal([]byte(raw), &bundle); err != nil {
		t.Fatalf("decode bundle: %v", err)
	}
	if bundle.UserID != auth.SeedUserID {
		t.Fatalf("user_id = %q", bundle.UserID)
	}
	if len(bundle.Sessions) != 1 {
		t.Fatalf("expected one session for the owner, got %d", len(bundle.Sessions))
	}
	for _, f := range bundle.Facts {
		if strings.Contains(f.Statement, otherMarker) {
			t.Fatalf("foreign fact in export: %q", f.Statement)
		}
	}
}

func TestExportIgnoresQueryScopeParameters(t *testing.T) {
	ts, _, _, otherMarker, otherUser := exportFixture(t)

	resp, err := http.Get(ts.URL + "/v1/export?user_id=" + otherUser + "&tenant_id=" + auth.SeedTenantID)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	defer resp.Body.Close()
	buf := make([]byte, 32<<10)
	var raw strings.Builder
	for {
		n, err := resp.Body.Read(buf)
		raw.Write(buf[:n])
		if err != nil {
			break
		}
	}
	if strings.Contains(raw.String(), otherMarker) {
		t.Fatal("query parameters changed the export scope")
	}
}

func TestExportFormats(t *testing.T) {
	ts, _, ownerMarker, _, _ := exportFixture(t)

	for _, format := range []string{"ndjson", "markdown"} {
		resp, err := http.Get(ts.URL + "/v1/export?format=" + format)
		if err != nil {
			t.Fatalf("%s: %v", format, err)
		}
		buf := make([]byte, 32<<10)
		var raw strings.Builder
		for {
			n, err := resp.Body.Read(buf)
			raw.Write(buf[:n])
			if err != nil {
				break
			}
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s status = %d", format, resp.StatusCode)
		}
		if !strings.Contains(raw.String(), ownerMarker) {
			t.Fatalf("%s export lost the owner's memory", format)
		}
		if format == "ndjson" && !strings.Contains(raw.String(), `"type":"event"`) {
			t.Fatalf("ndjson has no event records")
		}
	}

	resp, err := http.Get(ts.URL + "/v1/export?format=xml")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad format status = %d", resp.StatusCode)
	}
}

func TestExportRequiresReadScope(t *testing.T) {
	ts, authenticator, _, _, _ := exportFixture(t)
	authenticator.principal.Scopes = []string{"memory.write"}

	resp, err := http.Get(ts.URL + "/v1/export")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}
