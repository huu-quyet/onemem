package e2e

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
	"github.com/huu-quyet/onemem/pkg/onemem"
)

// TestServiceActsForUsers drives one service token on behalf of several users
// and checks that each gets only their own memory, and that no other credential
// can name a user.
func TestServiceActsForUsers(t *testing.T) {
	ctx := context.Background()
	dsn := testpg.DSN(t)
	st, err := postgres.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	admin, err := postgres.OpenAdmin(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	ka, err := auth.NewAPIKey(st)
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, config.Config{AuthMode: config.ModeHubManaged, DBURL: dsn, DataDir: t.TempDir()}, st, ka, "")

	tenant := func() string {
		slug := "svc-" + randomSuffix()
		if _, err := admin.CreateTenant(ctx, slug, slug); err != nil {
			t.Fatal(err)
		}
		return slug
	}
	client := func(slug, ref, kind string, scopes ...string) *onemem.Client {
		if _, err := admin.CreateUserKind(ctx, slug, ref, ref, kind); err != nil {
			t.Fatal(err)
		}
		token, _, _, err := admin.CreateToken(ctx, slug, ref, "test", scopes, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		c, err := onemem.NewClient(h.srv.URL, token)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	all := []string{"memory.read", "memory.write", "memory.forget", "memory.delegate"}
	acme, globex := tenant(), tenant()
	service := client(acme, "chat-service", "service", all...)
	foreign := client(globex, "chat-service", "service", all...)

	seen := func(c *onemem.Client) string {
		t.Helper()
		res, err := c.Recall(ctx, onemem.RecallRequest{Query: "favourite colour"})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, it := range res.Items {
			out = append(out, it.Content)
		}
		return strings.Join(out, "|")
	}
	for i, c := range []*onemem.Client{service.ForUser("7:1"), service.ForUser("7:2"), foreign.ForUser("7:1")} {
		if _, err := c.Retain(ctx, onemem.RetainRequest{SessionID: "chat", Content: fmt.Sprintf("my favourite colour is shade%d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	for i, c := range []*onemem.Client{service.ForUser("7:1"), service.ForUser("7:2"), foreign.ForUser("7:1")} {
		got := seen(c)
		if !strings.Contains(got, fmt.Sprintf("shade%d", i)) || strings.Count(got, "shade") != 1 {
			t.Errorf("user %d sees %q", i, got)
		}
	}
	// Events work the same way: the service does not know the user's UUID.
	content := "my favourite colour is shade9"
	receipt, err := service.ForUser("7:3").Remember(ctx, []onemem.Event{
		{SchemaVersion: 1, EventID: uuid.NewString(), SessionID: "0190f3a2-0000-7c4e-9b21-0000000000c3", Kind: "session_start",
			Session: &event.Session{Source: "startup"}, Provenance: event.Provenance{Adapter: "svc/test"}},
		{SchemaVersion: 1, EventID: uuid.NewString(), SessionID: "0190f3a2-0000-7c4e-9b21-0000000000c3", Kind: "turn",
			Role: "user", Content: &content, Provenance: event.Provenance{Adapter: "svc/test"}},
	})
	if err != nil || len(receipt.Accepted) != 2 {
		t.Fatalf("events without identity: %+v, %v", receipt, err)
	}
	if got := seen(service.ForUser("7:3")); !strings.Contains(got, "shade9") || strings.Count(got, "shade") != 1 {
		t.Errorf("user 7:3 sees %q", got)
	}
	stamped := testpg.SQL(t, dsn)
	var bySelf, byService int
	if err := stamped.QueryRow(`SELECT count(*) FILTER (WHERE extra->>'x-exp.service_id' IS NULL),
			count(*) FILTER (WHERE extra->>'x-exp.service_id' ~ '^[0-9a-f-]{36}$') FROM onemem.events`).Scan(&bySelf, &byService); err != nil {
		t.Fatal(err)
	}
	if bySelf != 0 || byService == 0 {
		t.Errorf("%d events do not name the service that sent them, %d do", bySelf, byService)
	}
	if got := seen(service); got != "" {
		t.Errorf("the service's own memory holds a user's: %q", got)
	}

	res, err := service.ForUser("7:1").Forget(ctx, onemem.ForgetRequest{Selector: onemem.ForgetSelector{SessionID: sessionOf(t, service.ForUser("7:1"))}, DryRun: new(false)})
	if err != nil {
		t.Fatal(err)
	}
	if got := seen(service.ForUser("7:1")); strings.Contains(got, "shade") {
		t.Errorf("forgotten memory is still recalled: %q (%+v)", got, res)
	}
	if got := seen(service.ForUser("7:2")); !strings.Contains(got, "shade1") {
		t.Errorf("forgetting one user changed another: %q", got)
	}
	tenantID, err := admin.TenantIDBySlug(ctx, acme)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := admin.AuditChain(ctx, tenantID)
	if err != nil {
		t.Fatal(err)
	}
	forgot := false
	for _, row := range rows {
		forgot = forgot || (row.Action == "memory.forget" && strings.Contains(fmt.Sprintf("%s", row.Detail), "service_id"))
	}
	if !forgot {
		t.Error("the audit log does not name the service behind the forget")
	}

	if _, err := admin.CreateUser(ctx, acme, "gone", "gone"); err != nil {
		t.Fatal(err)
	}
	goneID, err := st.UserByExternalRef(ctx, tenantID, "gone")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DisableScimUser(ctx, tenantID, goneID); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		c      *onemem.Client
		status int
	}{
		"service without the scope":     {client(acme, "plain", "service", "memory.read").ForUser("7:1"), http.StatusForbidden},
		"person with the scope":         {client(acme, "alice", "user", all...).ForUser("7:1"), http.StatusForbidden},
		"admin scope does not imply it": {client(acme, "root", "service", "memory.admin").ForUser("7:1"), http.StatusForbidden},
		"another service":               {service.ForUser("plain"), http.StatusForbidden},
		"disabled user":                 {service.ForUser("gone"), http.StatusForbidden},
		"malformed id":                  {service.ForUser("a b"), http.StatusBadRequest},
		"id over the limit":             {service.ForUser(strings.Repeat("x", 201)), http.StatusBadRequest},
	} {
		_, err := tc.c.Recall(ctx, onemem.RecallRequest{Query: "colour"})
		if apiErr, ok := err.(*onemem.APIError); !ok || apiErr.Status != tc.status {
			t.Errorf("%s: %v, want status %d", name, err, tc.status)
		}
	}
}

func sessionOf(t *testing.T, c *onemem.Client) string {
	t.Helper()
	got, err := c.Retain(context.Background(), onemem.RetainRequest{SessionID: "chat", Content: "thanks"})
	if err != nil {
		t.Fatal(err)
	}
	return got.SessionID
}
