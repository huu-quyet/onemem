package retrieve

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/modelclient"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/domain/policy"
)

// lexicalStore answers the lexical and journal sources from fixed rows and
// records whether the vector source ran. Every other store method is unused
// by Recall and panics through the nil embedded interface.
type lexicalStore struct {
	Store
	dim          int
	vectorCalled bool
}

func (s *lexicalStore) RecallFacts(context.Context, domain.Scope, domain.Query) ([]domain.FactHit, error) {
	return []domain.FactHit{{ID: "f1", Kind: "fact", Statement: "the user prefers postgres", Confidence: 0.9, ValidFrom: time.Now().Add(-time.Hour)}}, nil
}

func (s *lexicalStore) RecallEvents(context.Context, domain.Scope, domain.Query) ([]domain.EventHit, error) {
	return nil, nil
}

// RecallFactsGraph is the entity-graph source. This fixture has no entities, so
// it contributes nothing; it must still answer rather than panic through the
// embedded nil interface.
func (s *lexicalStore) RecallFactsGraph(context.Context, domain.Scope, domain.Query) ([]domain.FactHit, error) {
	return nil, nil
}

func (s *lexicalStore) RecallFactsVector(context.Context, domain.Scope, domain.Query, []float32) ([]domain.FactHit, error) {
	s.vectorCalled = true
	return []domain.FactHit{{ID: "f2", Kind: "fact", Statement: "database choice: postgres", Confidence: 0.9, ValidFrom: time.Now().Add(-time.Hour)}}, nil
}

func (s *lexicalStore) IndexMeta(context.Context) (domain.IndexMeta, error) {
	return domain.IndexMeta{Model: "m", Dim: s.dim, Version: 1}, nil
}

// slowEmbedServer answers /embeddings after delay with a 4-dim vector.
func slowEmbedServer(t *testing.T, delay time.Duration) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[1,0,0,0]}]}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func embedClient(t *testing.T, url string, queryTimeout time.Duration) *modelclient.Client {
	t.Helper()
	c, err := modelclient.New(modelclient.Settings{
		BaseURL: url, Model: "fake-embed", Dim: 4, QueryTimeout: queryTimeout,
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func recallOnce(t *testing.T, r *Retriever) (Result, time.Duration) {
	t.Helper()
	started := time.Now()
	res, err := r.Recall(context.Background(), domain.Scope{TenantID: "t", UserID: "u"}, Query{Text: "postgres", Facts: true}, policy.Default())
	if err != nil {
		t.Fatalf("Recall: %v", err)
	}
	return res, time.Since(started)
}

// A slow embedding provider degrades recall to the lexical sources with
// embed_timeout, and the request is bounded by the configured query timeout
// (ONEMEM_EMBEDDING_QUERY_TIMEOUT_MS) rather than by the provider.
func TestRecallDegradesToLexicalWhenQueryEmbedTimesOut(t *testing.T) {
	srv := slowEmbedServer(t, 2*time.Second)
	st := &lexicalStore{dim: 4}
	r := &Retriever{Store: st, Embedder: embedClient(t, srv.URL, 30*time.Millisecond)}

	var worst time.Duration
	for i := 0; i < 5; i++ {
		res, took := recallOnce(t, r)
		if !slices.Contains(res.Degraded, llm.CodeTimeout) {
			t.Fatalf("degraded = %v, want %s", res.Degraded, llm.CodeTimeout)
		}
		if len(res.Items) == 0 || res.Items[0].ID != "f1" {
			t.Fatalf("items = %+v, want the lexical hit", res.Items)
		}
		worst = max(worst, took)
	}
	if st.vectorCalled {
		t.Fatal("vector source ran without a query vector")
	}
	// Deadline plus a generous allowance for the in-memory lexical sources
	// and scheduler noise; far below the provider's 2 s.
	if worst > 30*time.Millisecond+500*time.Millisecond {
		t.Fatalf("slowest recall took %s; the query timeout did not bound it", worst)
	}
}

// The configured query timeout replaces the 50 ms default: a provider that
// answers in ~120 ms degrades under the default and succeeds under 1 s.
func TestRecallHonoursConfiguredQueryTimeout(t *testing.T) {
	srv := slowEmbedServer(t, 120*time.Millisecond)

	short := &Retriever{Store: &lexicalStore{dim: 4}, Embedder: embedClient(t, srv.URL, 0)}
	res, _ := recallOnce(t, short)
	if !slices.Contains(res.Degraded, llm.CodeTimeout) {
		t.Fatalf("default deadline: degraded = %v, want %s", res.Degraded, llm.CodeTimeout)
	}

	st := &lexicalStore{dim: 4}
	long := &Retriever{Store: st, Embedder: embedClient(t, srv.URL, time.Second)}
	res, _ = recallOnce(t, long)
	if len(res.Degraded) != 0 {
		t.Fatalf("configured deadline: degraded = %v, want none", res.Degraded)
	}
	if !st.vectorCalled {
		t.Fatal("vector source did not run")
	}
	if !slices.ContainsFunc(res.Items, func(it Item) bool { return it.ID == "f2" }) {
		t.Fatalf("items = %+v, want the vector hit fused in", res.Items)
	}

	// An explicit Retriever deadline still wins over the embedder's.
	pinned := &Retriever{Store: &lexicalStore{dim: 4}, Embedder: embedClient(t, srv.URL, time.Second), EmbedDeadline: 10 * time.Millisecond}
	res, _ = recallOnce(t, pinned)
	if !slices.Contains(res.Degraded, llm.CodeTimeout) {
		t.Fatalf("explicit deadline: degraded = %v", res.Degraded)
	}
}

func TestRecallWithoutEmbedderReportsNoEmbedding(t *testing.T) {
	res, _ := recallOnce(t, &Retriever{Store: &lexicalStore{dim: 4}})
	if !slices.Contains(res.Degraded, llm.CodeNoEmbedding) {
		t.Fatalf("degraded = %v", res.Degraded)
	}
}
