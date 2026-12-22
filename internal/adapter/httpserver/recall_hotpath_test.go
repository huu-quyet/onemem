package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/cache"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/domain/policy"
)

// withPolicy overrides the fallback policy before the server starts. Tests use
// it to opt a tenant into C6 or rerank without touching the frozen default.
func withPolicy(mut func(*policy.Policy)) func(*Server) {
	return func(s *Server) {
		pol := s.fallback.Policy
		mut(&pol)
		pv, err := policy.Version(pol)
		if err != nil {
			panic(err)
		}
		s.fallback = policy.Resolved{Policy: pol, Version: pv}
		s.policies = policy.NewResolver(pol, pv, nil, 0)
	}
}

type recallOut struct {
	Items []recallItem `json:"items"`
	Cache cacheInfo    `json:"cache"`
}

func recallFull(t *testing.T, ts *httptest.Server, query string) recallOut {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"query": query, "budget_tokens": 4000})
	resp, err := http.Post(ts.URL+"/v1/recall", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("recall: %d %s", resp.StatusCode, b)
	}
	var out recallOut
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func startSession(t *testing.T, ts *httptest.Server, sessionID, hostID string) {
	t.Helper()
	postEvents(t, ts, event.Event{
		SchemaVersion: 1,
		EventID:       uuid.Must(uuid.NewV7()).String(),
		TenantID:      auth.SeedTenantID, UserID: auth.SeedUserID, AgentID: "claude-code",
		SessionID: sessionID, BranchID: uuid.Nil.String(), Seq: seqPtr(1),
		Ts: time.Now().UTC().Format(time.RFC3339Nano), Kind: event.KindSessionStart,
		Session:    &event.Session{Source: "startup"},
		Provenance: event.Provenance{Adapter: "claude-code/hook", AdapterVersion: "1.0.0", HostSessionID: hostID},
	})
}

func seedTurn(t *testing.T, ts *httptest.Server, sessionID, hostID, content string, seq int64) {
	turn := event.Event{
		SchemaVersion: 1,
		EventID:       uuid.Must(uuid.NewV7()).String(),
		TenantID:      auth.SeedTenantID, UserID: auth.SeedUserID, AgentID: "claude-code",
		SessionID: sessionID, BranchID: uuid.Nil.String(), Seq: seqPtr(seq),
		Ts: time.Now().UTC().Format(time.RFC3339Nano), Kind: event.KindTurn, Role: event.RoleUser,
		Content:    &content,
		Provenance: event.Provenance{Adapter: "claude-code/hook", AdapterVersion: "1.0.0", HostSessionID: hostID},
	}
	postEvents(t, ts, turn)
}

func TestSemanticCacheHitMissAndForgetEviction(t *testing.T) {
	ts, _ := newTestServerAt(t, cache.NewLRU(256), 0, withPolicy(func(p *policy.Policy) {
		p.Retrieval.C6 = &policy.SemanticCachePolicy{Enabled: true}
	}))
	sessionID := uuid.Must(uuid.NewV7()).String()
	hostID := "host-" + sessionID
	const marker = "SEMANTIC-CACHE-MARKER-9911"

	postEvents(t, ts, event.Event{
		SchemaVersion: 1,
		EventID:       uuid.Must(uuid.NewV7()).String(),
		TenantID:      auth.SeedTenantID, UserID: auth.SeedUserID, AgentID: "claude-code",
		SessionID: sessionID, BranchID: uuid.Nil.String(), Seq: seqPtr(1),
		Ts: time.Now().UTC().Format(time.RFC3339Nano), Kind: event.KindSessionStart,
		Session:    &event.Session{Source: "startup"},
		Provenance: event.Provenance{Adapter: "claude-code/hook", AdapterVersion: "1.0.0", HostSessionID: hostID},
	})
	seedTurn(t, ts, sessionID, hostID, marker+" stays here", 2)

	first := recallFull(t, ts, marker)
	if first.Cache.C6 != "miss" {
		t.Fatalf("first c6 = %q, want miss", first.Cache.C6)
	}
	if !containsMarker(contentsOf(first.Items), marker) {
		t.Fatalf("first recall missing marker: %v", contentsOf(first.Items))
	}

	second := recallFull(t, ts, marker)
	if second.Cache.C6 != "hit" {
		t.Fatalf("second c6 = %q, want hit", second.Cache.C6)
	}

	resp, err := http.Post(ts.URL+"/v1/forget", "application/json",
		bytes.NewReader([]byte(`{"selector":{"session_id":"`+sessionID+`"}}`)))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("forget: %d", resp.StatusCode)
	}

	after := recallFull(t, ts, marker)
	if after.Cache.C6 != "miss" {
		t.Fatalf("after forget c6 = %q, want miss", after.Cache.C6)
	}
	if containsMarker(contentsOf(after.Items), marker) {
		t.Fatalf("marker survived forget via C6: %v", contentsOf(after.Items))
	}
}

func TestSemanticCacheIsOffByDefault(t *testing.T) {
	ts, _ := newTestServerAt(t, cache.NewLRU(256), 0)
	body, _ := json.Marshal(map[string]any{"query": "anything", "budget_tokens": 4000})
	resp, err := http.Post(ts.URL+"/v1/recall", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Cache map[string]any `json:"cache"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if _, ok := out.Cache["c6"]; ok {
		t.Fatalf("default policy exposed c6: %v", out.Cache)
	}
}

func contentsOf(items []recallItem) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.Content)
	}
	return out
}

type stubServerReranker struct {
	scores []float64
	calls  int
}

func (s *stubServerReranker) Model() string { return "stub-rerank" }

func (s *stubServerReranker) Rerank(_ context.Context, _ string, docs []string) ([]float64, error) {
	s.calls++
	out := make([]float64, len(docs))
	for i := range out {
		out[i] = float64(i)
	}
	return out, nil
}

func TestRerankReordersRecallButKeepsFusedOrderWhenOff(t *testing.T) {
	stub := &stubServerReranker{}
	var srv *Server
	ts, _ := newTestServerAt(t, cache.NewNop(), 0,
		func(s *Server) {
			srv = s
			s.WithReranker(stub)
		},
	)
	sessionID := uuid.Must(uuid.NewV7()).String()
	hostID := "host-" + sessionID
	const marker = "RERANK-ALPHA"
	startSession(t, ts, sessionID, hostID)
	seedTurn(t, ts, sessionID, hostID, marker+" first", 2)
	seedTurn(t, ts, sessionID, hostID, marker+" second", 3)
	seedTurn(t, ts, sessionID, hostID, marker+" third", 4)

	// Fused path: the profile is attached but the policy leaves it off.
	off := recallFull(t, ts, marker)
	if stub.calls != 0 {
		t.Fatalf("reranker calls = %d, want 0 while disabled", stub.calls)
	}
	if len(off.Items) < 3 {
		t.Fatalf("items = %d, want 3", len(off.Items))
	}
	for i := 1; i < len(off.Items); i++ {
		if off.Items[i-1].Score < off.Items[i].Score {
			t.Fatalf("fused order broken at %d: %v < %v", i, off.Items[i-1].Score, off.Items[i].Score)
		}
	}

	// Opt the tenant in, then the stub reverses the fused order.
	pol := srv.fallback.Policy
	pol.Retrieval.Rerank = &policy.RerankPolicy{Enabled: true, TopIn: 20, TopOut: 8, TimeoutMS: 150}
	pv, err := policy.Version(pol)
	if err != nil {
		t.Fatal(err)
	}
	srv.fallback = policy.Resolved{Policy: pol, Version: pv}
	srv.policies = policy.NewResolver(pol, pv, nil, 0)

	on := recallFull(t, ts, marker)
	if stub.calls != 1 {
		t.Fatalf("reranker calls = %d, want 1", stub.calls)
	}
	if on.Cache.C3 != "miss" {
		t.Fatalf("c3 = %q", on.Cache.C3)
	}
	if len(on.Items) != len(off.Items) {
		t.Fatalf("item count changed: %d -> %d", len(off.Items), len(on.Items))
	}
	if on.Items[0].Content == off.Items[0].Content {
		t.Fatalf("rerank did not reorder: first item still %q", on.Items[0].Content)
	}
	if on.Items[0].Content != off.Items[len(off.Items)-1].Content {
		t.Fatalf("rerank order = %q, want fused tail %q", on.Items[0].Content, off.Items[len(off.Items)-1].Content)
	}
}
