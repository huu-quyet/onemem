package e2e

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/mcp"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
	"github.com/huu-quyet/onemem/pkg/onemem"
)

// mcpTools is the complete MCP tool surface. Curation (promote, deprecate,
// accepting a fact or skill) is a human action on the hub and must never be
// reachable from a model through MCP. feedback records a verdict and changes no
// memory and no ranking.
var mcpTools = []string{"decide", "explore", "feedback", "forget", "note", "recall", "retain"}

// connectMCP runs the MCP tool server against a real hub URL and returns a
// client session, the way `onemem mcp` serves a host over stdio.
func connectMCP(t *testing.T, hubURL, token string, p auth.Principal) *mcpsdk.ClientSession {
	t.Helper()
	client, err := onemem.NewClient(hubURL, token, onemem.WithRetry(onemem.NoRetry))
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	srv := mcp.New(mcp.Options{Backend: client, TenantID: p.TenantID, UserID: p.UserID, AgentID: "claude-code", Version: "e2e"})
	clientT, serverT := mcpsdk.NewInMemoryTransports()
	ss, err := srv.MCP().Connect(ctx, serverT, nil)
	if err != nil {
		t.Fatalf("connect server: %v", err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "e2e-host", Version: "1"}, nil).Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatalf("connect client: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// callTool returns the tool's text and whether it reported a tool error.
func callTool(t *testing.T, cs *mcpsdk.ClientSession, name string, args map[string]any) (string, bool, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return "", false, err
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcpsdk.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String(), res.IsError, nil
}

// assertNoCurationTools checks the advertised tool list is exactly mcpTools
// and that calling a curation verb fails.
func assertNoCurationTools(t *testing.T, cs *mcpsdk.ClientSession) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	list, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	var names []string
	for _, tool := range list.Tools {
		names = append(names, tool.Name)
	}
	sort.Strings(names)
	if strings.Join(names, ",") != strings.Join(mcpTools, ",") {
		t.Fatalf("MCP tools = %v, want exactly %v", names, mcpTools)
	}
	for _, verb := range []string{"promote", "deprecate", "curate", "accept"} {
		text, isErr, err := callTool(t, cs, verb, map[string]any{"id": "x"})
		if err == nil && !isErr {
			t.Fatalf("MCP tool %q answered without error: %s", verb, text)
		}
	}
}

// storedKinds lists the kinds of every event the hub holds for a principal.
func storedKinds(t *testing.T, st *postgres.Store, p auth.Principal) []string {
	t.Helper()
	scope := domain.Scope{TenantID: p.TenantID, UserID: p.UserID}
	sessions, err := st.ListSessions(context.Background(), scope)
	if err != nil {
		t.Fatalf("sessions: %v", err)
	}
	var kinds []string
	for _, s := range sessions {
		evs, err := st.EventsBySession(context.Background(), scope, s.ID)
		if err != nil {
			t.Fatalf("events: %v", err)
		}
		for _, ev := range evs {
			kinds = append(kinds, string(ev.Kind))
		}
	}
	return kinds
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// TestMCPCannotCurate covers the MCP side of the curation boundary against a
// real hub: the tool list has no curation verb, an unknown verb fails, and a
// token without memory.curate cannot write a note or a decision through MCP
// (the hub refuses with insufficient_scope and stores nothing). A token that
// holds memory.curate writes both, which shows the refusal is the scope check
// and not a broken tool.
func TestMCPCannotCurate(t *testing.T) {
	ctx := context.Background()
	path := testpg.DSN(t)
	st, err := postgres.Open(ctx, path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(st.Close)
	// The embedded authenticator seeds the local tenant and user rows.
	if _, err := auth.Embedded(ctx, st, "local", "local"); err != nil {
		t.Fatalf("seed: %v", err)
	}
	sw := &principalSwitch{p: auth.Principal{
		TenantID: auth.SeedTenantID, UserID: auth.SeedUserID, AgentID: "claude-code",
		Scopes: []string{"memory.read", "memory.write", "memory.forget"},
	}}
	cfg := config.Config{AuthMode: config.ModeEmbedded, DBURL: path, DataDir: t.TempDir()}
	h := newHarness(t, cfg, st, sw, "")

	t.Run("without curate scope", func(t *testing.T) {
		cs := connectMCP(t, h.srv.URL, "", sw.p)
		assertNoCurationTools(t, cs)

		text, isErr, err := callTool(t, cs, "note", map[string]any{"content": "deploys go through CI"})
		if err != nil || !isErr || !strings.Contains(text, "insufficient_scope") {
			t.Fatalf("note without memory.curate: err=%v isErr=%v text=%q", err, isErr, text)
		}
		text, isErr, err = callTool(t, cs, "decide", map[string]any{"statement": "use PostgreSQL 16"})
		if err != nil || !isErr || !strings.Contains(text, "insufficient_scope") {
			t.Fatalf("decision without memory.curate: err=%v isErr=%v text=%q", err, isErr, text)
		}
		kinds := storedKinds(t, st, sw.p)
		if contains(kinds, string(event.KindNote)) || contains(kinds, string(event.KindDecision)) {
			t.Fatalf("the hub stored curated memory without the scope: %v", kinds)
		}
	})

	t.Run("with curate scope", func(t *testing.T) {
		sw.p.Scopes = append(sw.p.Scopes, "memory.curate")
		cs := connectMCP(t, h.srv.URL, "", sw.p)
		assertNoCurationTools(t, cs)
		if text, isErr, err := callTool(t, cs, "note", map[string]any{"content": "deploys go through CI"}); err != nil || isErr {
			t.Fatalf("note: err=%v text=%q", err, text)
		}
		if text, isErr, err := callTool(t, cs, "decide", map[string]any{"statement": "use PostgreSQL 16"}); err != nil || isErr {
			t.Fatalf("decision: err=%v text=%q", err, text)
		}
		kinds := storedKinds(t, st, sw.p)
		if !contains(kinds, string(event.KindNote)) || !contains(kinds, string(event.KindDecision)) {
			t.Fatalf("note and decision not stored: %v", kinds)
		}
	})

	// The registry curation routes stay unreachable for the write-only token
	// MCP hosts are issued, whatever the model asks for.
	t.Run("registry promote needs curate", func(t *testing.T) {
		sw.p.Scopes = []string{"memory.read", "memory.write", "memory.forget"}
		status, body := h.do(http.MethodPost, "/v1/skills/00000000-0000-0000-0000-000000000000/promote", map[string]any{})
		if status != http.StatusForbidden || !strings.Contains(string(body), "insufficient_scope") {
			t.Fatalf("promote without curate: %d %s", status, body)
		}
	})
}
