package onemem_test

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/httpserver"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
	. "github.com/huu-quyet/onemem/pkg/onemem" // the hub imports this package, so these tests stand outside it
)

// testIdentity is who the test events are captured as.
type testIdentity struct{ TenantID, UserID, AgentID string }

// seedIdentity is the local tenant and user every fresh database is seeded with.
func seedIdentity() testIdentity {
	return testIdentity{TenantID: auth.SeedTenantID, UserID: auth.SeedUserID, AgentID: "claude-code"}
}

func newEvent(id testIdentity, sessionID string, kind Kind, mutate func(*Event)) Event {
	ev := Event{
		SchemaVersion: 1,
		EventID:       uuid.Must(uuid.NewV7()).String(),
		TenantID:      id.TenantID,
		UserID:        id.UserID,
		AgentID:       id.AgentID,
		SessionID:     sessionID,
		Ts:            time.Now().UTC().Format(time.RFC3339Nano),
		Kind:          kind,
		Provenance:    EventProvenance{Adapter: "onemem/sdk-test", AdapterVersion: "1"},
	}
	if mutate != nil {
		mutate(&ev)
	}
	return ev
}

func text(s string) *string { return &s }

func sessionStart(id testIdentity, session string) Event {
	return newEvent(id, session, KindSessionStart, func(ev *Event) {
		ev.Session = &Session{Source: SourceStartup}
	})
}

func TestClientRememberRecallForget(t *testing.T) {
	ctx := context.Background()
	e := newHTTPHub(t)
	id := seedIdentity()
	session := uuid.NewString()

	turn := newEvent(id, session, KindTurn, func(ev *Event) {
		ev.Role = RoleUser
		ev.Content = text("we deploy on fridays after the freeze lifts")
	})
	note := newEvent(id, session, KindNote, func(ev *Event) {
		ev.Content = text("deploy policy: friday afternoon, no hotfixes after 16:00")
		ev.Note = &Note{Tags: []string{"policy", "deploy"}}
	})

	rec, err := e.Remember(ctx, []Event{sessionStart(id, session), turn, note})
	if err != nil {
		t.Fatalf("remember: %v", err)
	}
	if len(rec.Accepted) != 3 || rec.Accepted[2].Seq <= rec.Accepted[0].Seq || rec.RequestID == "" {
		t.Fatalf("receipt = %+v", rec)
	}

	again, err := e.Remember(ctx, []Event{note})
	if err != nil {
		t.Fatalf("re-remember: %v", err)
	}
	if len(again.Duplicates) != 1 || len(again.Accepted) != 0 {
		t.Fatalf("duplicate receipt = %+v", again)
	}

	res, err := e.Recall(ctx, RecallRequest{Query: "deploy policy", AgentID: "claude-code", IncludeContext: true, BudgetTokens: 4000})
	if err != nil {
		t.Fatalf("recall: %v", err)
	}
	if len(res.Items) == 0 {
		t.Fatalf("recall returned no items (degraded %v)", res.Degraded)
	}
	for _, item := range res.Items {
		if item.Content == "" || len(item.Provenance.EventIDs) == 0 {
			t.Fatalf("item lacks content or provenance: %+v", item)
		}
	}
	if res.Context == nil || res.Context.Rendered == "" {
		t.Fatalf("recall rendered no context: %+v", res)
	}

	dry, err := e.Forget(ctx, ForgetRequest{Selector: ForgetSelector{SessionID: session}})
	if err != nil {
		t.Fatalf("forget dry run: %v", err)
	}
	if !dry.DryRun || (dry.Tombstones == 0 && dry.FactsClosed == 0) {
		t.Fatalf("dry run = %+v", dry)
	}

	real, err := e.Forget(ctx, ForgetRequest{Selector: ForgetSelector{SessionID: session}, DryRun: new(false)})
	if err != nil {
		t.Fatalf("forget: %v", err)
	}
	if real.DryRun || real.Tombstones == 0 {
		t.Fatalf("real forget = %+v", real)
	}
}

func TestClientCompact(t *testing.T) {
	ctx := context.Background()
	e := newHTTPHub(t)
	id := seedIdentity()
	session := uuid.NewString()

	events := []Event{sessionStart(id, session)}
	for i := 0; i < 8; i++ {
		content := "turn number " + string(rune('a'+i)) + " with enough words to count toward the token budget"
		events = append(events, newEvent(id, session, KindTurn, func(ev *Event) {
			ev.Role = RoleUser
			ev.Content = &content
		}))
	}
	if _, err := e.Remember(ctx, events); err != nil {
		t.Fatalf("remember: %v", err)
	}
	res, err := e.Compact(ctx, CompactRequest{SessionID: session, TargetTokens: 1200})
	if err != nil {
		t.Fatalf("compact: %v", err)
	}
	if res.Generation == 0 || res.EventRange.ToSeq == 0 {
		t.Fatalf("compact result = %+v", res)
	}
}

func TestClientProfileMissing(t *testing.T) {
	e := newHTTPHub(t)
	_, err := e.Profile(context.Background(), "claude-code")
	if !IsNotFound(err) {
		t.Fatalf("err = %v, want not found", err)
	}
}

// TestClientSurfacesServerValidation pins the error codes a caller branches on.
func TestClientSurfacesServerValidation(t *testing.T) {
	ctx := context.Background()
	e := newHTTPHub(t)
	id := seedIdentity()
	session := uuid.NewString()

	badAgent := testIdentity{TenantID: id.TenantID, UserID: id.UserID, AgentID: "Not_A_Host"}
	_, err := e.Remember(ctx, []Event{sessionStart(badAgent, session)})
	if !errors.Is(err, ErrInvalid) || Code(err) != "invalid_request" || !strings.Contains(err.Error(), "agent_id") {
		t.Fatalf("malformed agent: err = %v", err)
	}

	// Any well-formed agent id plugs in: the agent row is registered on first use.
	anyAgent := testIdentity{TenantID: id.TenantID, UserID: id.UserID, AgentID: "my-custom-agent"}
	if _, err := e.Remember(ctx, []Event{sessionStart(anyAgent, uuid.NewString())}); err != nil {
		t.Fatalf("custom agent: %v", err)
	}

	other := testIdentity{TenantID: id.TenantID, UserID: uuid.NewString(), AgentID: "claude-code"}
	_, err = e.Remember(ctx, []Event{sessionStart(other, session)})
	if !errors.Is(err, ErrForbidden) || Code(err) != "tenant_mismatch" {
		t.Fatalf("foreign user: err = %v", err)
	}

	noProvenance := sessionStart(id, session)
	noProvenance.Provenance = EventProvenance{}
	_, err = e.Remember(ctx, []Event{noProvenance})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing provenance: err = %v", err)
	}
}

// newHTTPHub serves the hub handler on a real socket over its own database.
func newHTTPHub(t *testing.T) *Client {
	t.Helper()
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
	pol := policy.Default()
	pv, _ := policy.Version(pol)
	cfg := config.Config{AuthMode: config.ModeEmbedded, DBURL: path, MaxBodyBytes: 8 << 20}
	ts := httptest.NewServer(httpserver.New(cfg, st, pol, pv, a, "test").Handler())
	t.Cleanup(ts.Close)
	c, err := NewClient(ts.URL, "", WithRetry(NoRetry))
	if err != nil {
		t.Fatal(err)
	}
	return c
}
