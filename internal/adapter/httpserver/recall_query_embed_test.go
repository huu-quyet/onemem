package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/adapter/cache"
	"github.com/huu-quyet/onemem/internal/domain/llm"
)

// countingQueryEmbedder counts provider calls per embedding kind.
type countingQueryEmbedder struct {
	mu      sync.Mutex
	queries map[string]int
}

func (e *countingQueryEmbedder) Model() string { return "count-embed" }
func (e *countingQueryEmbedder) Dim() int      { return 4 }
func (e *countingQueryEmbedder) Embed(_ context.Context, kind llm.Kind, texts []string) ([][]float32, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if kind == llm.KindQuery {
		for _, t := range texts {
			e.queries[t]++
		}
	}
	out := make([][]float32, len(texts))
	for i := range texts {
		out[i] = []float32{1, 0, 0, 0}
	}
	return out, nil
}

// TestRecallEmbedsTheQueryOnce: a recall that renders context runs both the
// fused retrieval and the skill/procedure registry. Both need the query vector;
// the request must reach the provider once for it, not once per consumer.
func TestRecallEmbedsTheQueryOnce(t *testing.T) {
	emb := &countingQueryEmbedder{queries: map[string]int{}}
	ts, _ := newTestServerAt(t, cache.NewNop(), 0, func(s *Server) { s.WithEmbedder(emb) })
	sessionID := uuid.Must(uuid.NewV7()).String()
	hostID := "host-" + sessionID
	startSession(t, ts, sessionID, hostID)
	seedTurn(t, ts, sessionID, hostID, "the deploy freeze starts on friday", 2)

	const query = "when does the deploy freeze start"
	body, _ := json.Marshal(map[string]any{"query": query, "budget_tokens": 4000, "include_context": true})
	resp, err := http.Post(ts.URL+"/v1/recall", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("recall: %d %s", resp.StatusCode, b)
	}

	emb.mu.Lock()
	defer emb.mu.Unlock()
	if got := emb.queries[query]; got != 1 {
		t.Fatalf("query embedded %d times in one recall, want 1 (retrieve and registry must share it)", got)
	}
}
