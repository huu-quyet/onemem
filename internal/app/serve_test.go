package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// modelStub speaks the OpenAI wire format and records which model was called on
// which route.
type modelStub struct {
	mu    sync.Mutex
	calls []string
	dim   int
}

func (m *modelStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Model string   `json:"model"`
		Input []string `json:"input"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	m.mu.Lock()
	m.calls = append(m.calls, req.Model+" "+r.URL.Path)
	m.mu.Unlock()
	if r.URL.Path == "/v1/embeddings" {
		type row struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		}
		data := make([]row, len(req.Input))
		for i := range data {
			data[i] = row{i, make([]float32, m.dim)}
			data[i].Embedding[0] = 1
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{
		map[string]any{"message": map[string]any{"role": "assistant", "content": "stub answer"}},
	}})
}

func (m *modelStub) count(call string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, c := range m.calls {
		if c == call {
			n++
		}
	}
	return n
}

// TestServeWiresEveryModel runs the real composition root: each configured
// endpoint must be reached for its own job, and cancelling the context must stop
// the server cleanly.
func TestServeWiresEveryModel(t *testing.T) {
	dsn := testpg.DSN(t)
	stub := &modelStub{}
	if err := testpg.SQL(t, dsn).QueryRow(`SELECT embedding_dim FROM onemem.index_meta WHERE id = 'default'`).Scan(&stub.dim); err != nil {
		t.Fatal(err)
	}
	models := httptest.NewServer(stub)
	defer models.Close()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	t.Setenv("ONEMEM_AUTH_MODE", "embedded")
	// The disk cache outlives the process: sharing it would answer the recall
	// from an earlier run.
	t.Setenv("ONEMEM_CACHE_DIR", t.TempDir())
	t.Setenv("ONEMEM_DATA_DIR", t.TempDir())
	t.Setenv("ONEMEM_LLM_BASE_URL", models.URL+"/v1")
	t.Setenv("ONEMEM_LLM_MODEL", "big")
	t.Setenv("ONEMEM_EMBEDDING_BASE_URL", models.URL+"/v1")
	t.Setenv("ONEMEM_EMBEDDING_MODEL", "embedder")
	t.Setenv("ONEMEM_EMBEDDING_QUERY_TIMEOUT_MS", "5000")
	cfg, err := config.Load(config.Overrides{ListenAddr: addr, DBURL: dsn})
	if err != nil {
		t.Fatal(err)
	}
	endpoints, err := config.LoadModels()
	if err != nil {
		t.Fatal(err)
	}
	pol := policy.Default()
	budget := int64(10_000)
	pol.Compaction.Mode = "hub" // the default leaves summaries to the host agent
	pol.Retrieval.Rewrite = &policy.RewritePolicy{Enabled: true, BudgetTokensPerDay: &budget}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Serve(ctx, Options{Config: cfg, Models: endpoints, Policy: pol, PolicyVersion: "test"})
	}()

	base := "http://" + addr
	eventually(t, "server ready", func() bool {
		resp, err := http.Get(base + "/readyz")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})

	receipt := post(t, base+"/v1/memories", map[string]any{
		"agent_id": "planner", "session_id": "s1",
		"messages": []map[string]any{
			{"role": "user", "content": "We deploy OneMem on PostgreSQL 16."},
			{"role": "assistant", "content": "Noted."},
		},
	})
	post(t, base+"/v1/compact", map[string]any{"session_id": receipt["session_id"], "target_tokens": 2000})
	const chat, embed = "big /v1/chat/completions", "embedder /v1/embeddings"
	eventually(t, "compaction reaches the LLM", func() bool { return stub.count(chat) > 0 })
	// Rewrite shares the LLM with compaction, so only a further call proves it.
	before := stub.count(chat)
	post(t, base+"/v1/recall", map[string]any{"query": "where did we deploy it and why did they choose that"})
	eventually(t, "query rewrite reaches the LLM", func() bool { return stub.count(chat) > before })
	eventually(t, "recall reaches the embedding model", func() bool { return stub.count(embed) > 0 })

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve = %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Serve did not stop")
	}
}

func TestServeRefusesTheAdminLogin(t *testing.T) {
	dsn := testpg.DSN(t)
	t.Setenv("ONEMEM_ADMIN_DB_URL", dsn)
	err := Serve(context.Background(), Options{Config: config.Config{AuthMode: config.ModeHubManaged, DBURL: dsn}})
	if err == nil || !strings.Contains(err.Error(), "ONEMEM_ADMIN_DB_URL") {
		t.Fatalf("err = %v, want the admin login refused", err)
	}
}

func post(t *testing.T, url string, body any) map[string]any {
	t.Helper()
	b, _ := json.Marshal(body)
	resp, err := http.Post(url, "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted {
		t.Fatalf("%s = %d %v", url, resp.StatusCode, out)
	}
	return out
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}
