package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
	"github.com/huu-quyet/onemem/pkg/onemem"
)

// headers is an http.RoundTripper that sends fixed headers.
type headers map[string]string

func (h headers) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for k, v := range h {
		r.Header.Set(k, v)
	}
	return http.DefaultTransport.RoundTrip(r)
}

// TestMCPOverHTTP serves the tools from the hub itself: the token decides whose
// memory they reach, and every scope check of the API holds behind them.
func TestMCPOverHTTP(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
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
	slug := "mcp-" + randomSuffix()
	if _, err := admin.CreateTenant(ctx, slug, slug); err != nil {
		t.Fatal(err)
	}
	token := func(ref, kind string, scopes ...string) string {
		if _, err := admin.CreateUserKind(ctx, slug, ref, ref, kind); err != nil {
			t.Fatal(err)
		}
		secret, _, _, err := admin.CreateToken(ctx, slug, ref, "test", scopes, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return secret
	}
	connect := func(h2 headers, confirm bool) *mcpsdk.ClientSession {
		t.Helper()
		opts := &mcpsdk.ClientOptions{}
		if confirm {
			opts.ElicitationHandler = func(context.Context, *mcpsdk.ElicitRequest) (*mcpsdk.ElicitResult, error) {
				return &mcpsdk.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true}}, nil
			}
		}
		cs, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "host", Version: "1"}, opts).Connect(ctx,
			&mcpsdk.StreamableClientTransport{Endpoint: h.srv.URL + "/mcp", HTTPClient: &http.Client{Transport: h2}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cs.Close() })
		return cs
	}
	must := func(cs *mcpsdk.ClientSession, tool string, args map[string]any) string {
		t.Helper()
		text, isErr, err := callTool(t, cs, tool, args)
		if err != nil || isErr {
			t.Fatalf("%s: err=%v text=%q", tool, err, text)
		}
		return text
	}

	if status, _ := h.do(http.MethodPost, "/mcp", map[string]any{}); status != http.StatusUnauthorized {
		t.Fatalf("no token: status %d, want 401", status)
	}

	alice := token("alice", "user", "memory.read", "memory.write", "memory.forget", "memory.curate")
	bob := token("bob", "user", "memory.read", "memory.write")
	service := token("backend", "service", "memory.read", "memory.write", "memory.delegate")
	aliceMCP := connect(headers{"Authorization": "Bearer " + alice, "X-OneMem-Agent": "coder"}, true)
	bobMCP := connect(headers{"Authorization": "Bearer " + bob}, true)
	assertNoCurationTools(t, aliceMCP)

	// A decision becomes accepted only through the answer of the host's user.
	if text := must(aliceMCP, "decide", map[string]any{"statement": "deploys use the canary lane", "confirm": true}); !strings.Contains(text, `"accepted"`) {
		t.Fatalf("confirmed decision: %s", text)
	}
	var found struct {
		Items []struct {
			EventID string `json:"event_id"`
		} `json:"items"`
	}
	text := must(aliceMCP, "recall", map[string]any{"query": "canary lane deploys", "kinds": []string{"decision"}})
	if err := json.Unmarshal([]byte(text), &found); err != nil || len(found.Items) != 1 || found.Items[0].EventID == "" {
		t.Fatalf("own decision not recalled with its event id: %v %s", err, text)
	}
	// What recall returned is enough to replace the decision.
	must(aliceMCP, "decide", map[string]any{"statement": "deploys use the blue-green lane", "confirm": true, "supersedes_event_id": found.Items[0].EventID})
	if text := must(aliceMCP, "recall", map[string]any{"query": "deploys lane"}); strings.Contains(text, "canary") || !strings.Contains(text, "blue-green") {
		t.Fatalf("the replaced decision is still in force: %s", text)
	}
	// Accepting a proposal is replacing it with an accepted copy.
	var proposal struct {
		EventID string `json:"event_id"`
	}
	if err := json.Unmarshal([]byte(must(aliceMCP, "decide", map[string]any{"statement": "releases need two reviewers"})), &proposal); err != nil {
		t.Fatal(err)
	}
	must(aliceMCP, "decide", map[string]any{"statement": "releases need two reviewers", "confirm": true, "supersedes_event_id": proposal.EventID})
	if text := must(aliceMCP, "recall", map[string]any{"query": "releases reviewers", "kinds": []string{"decision"}}); strings.Count(text, "two reviewers") != 1 {
		t.Fatalf("want the accepted copy only: %s", text)
	}
	must(aliceMCP, "note", map[string]any{"content": "the importer lost rows", "mistake": "no transaction", "guard": "wrap the importer in a transaction"})
	if text := must(aliceMCP, "recall", map[string]any{"query": "importer lost rows"}); !strings.Contains(text, "wrap the importer") || strings.Count(text, "the importer lost rows") != 1 {
		t.Fatalf("lesson not recalled once with its guard: %s", text)
	}
	var judged struct {
		TraceID string `json:"trace_id"`
	}
	if err := json.Unmarshal([]byte(must(aliceMCP, "recall", map[string]any{"query": "importer lost rows"})), &judged); err != nil {
		t.Fatal(err)
	}
	must(aliceMCP, "feedback", map[string]any{"trace_id": judged.TraceID, "verdict": "useful"})
	if text, isErr, err := callTool(t, bobMCP, "feedback", map[string]any{"trace_id": judged.TraceID, "verdict": "wrong"}); err != nil || !isErr || !strings.Contains(text, "not_found") {
		t.Fatalf("another user judged the recall: err=%v isErr=%v text=%q", err, isErr, text)
	}
	if text := must(bobMCP, "recall", map[string]any{"query": "deploys lane"}); strings.Contains(text, "lane") {
		t.Fatalf("another user's decision leaked: %s", text)
	}
	if text, isErr, err := callTool(t, bobMCP, "decide", map[string]any{"statement": "x"}); err != nil || !isErr || !strings.Contains(text, "insufficient_scope") {
		t.Fatalf("decide without memory.curate: err=%v isErr=%v text=%q", err, isErr, text)
	}

	// The same session name reaches the same session over MCP and over the API.
	client, err := onemem.NewClient(h.srv.URL, alice)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := client.Retain(ctx, onemem.RetainRequest{AgentID: "coder", SessionID: "chat-1", Content: "we ship on Fridays"})
	if err != nil {
		t.Fatal(err)
	}
	if text := must(aliceMCP, "retain", map[string]any{"session_id": "chat-1", "content": "and never on Mondays"}); !strings.Contains(text, receipt.SessionID) || !strings.Contains(text, `"accepted":1`) {
		t.Fatalf("retain over MCP: %s, want one message in session %s", text, receipt.SessionID)
	}

	// A service names the user it acts for with the header of the API.
	for ref, want := range map[string]bool{"u-1": true, "u-2": false} {
		cs := connect(headers{"Authorization": "Bearer " + service, "X-OneMem-User": ref}, false)
		if want {
			must(cs, "retain", map[string]any{"content": "my badge number is teal-17"})
		}
		if got := strings.Contains(must(cs, "recall", map[string]any{"query": "badge number"}), "teal-17"); got != want {
			t.Fatalf("user %s sees the badge: %v, want %v", ref, got, want)
		}
	}

	bad := connectError(ctx, h.srv.URL+"/mcp", headers{"Authorization": "Bearer " + alice, "X-OneMem-Agent": "Not Valid"})
	if bad == nil {
		t.Fatal("an invalid agent name was accepted")
	}
}

// connectError returns the error of a connection that should fail.
func connectError(ctx context.Context, url string, h headers) error {
	cs, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "host", Version: "1"}, nil).Connect(ctx,
		&mcpsdk.StreamableClientTransport{Endpoint: url, HTTPClient: &http.Client{Transport: h}}, nil)
	if err == nil {
		_ = cs.Close()
	}
	return err
}
