package modelclient

import (
	"context"
	"errors"
	"github.com/huu-quyet/onemem/internal/domain/llm"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// flakyServer answers with failStatus for the first fails requests, then with
// an embedding or chat body depending on the path.
func flakyServer(t *testing.T, fails int32, failStatus int) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n <= fails {
			w.WriteHeader(failStatus)
			_, _ = w.Write([]byte(`{"error":"busy"}`))
			return
		}
		if r.URL.Path == "/chat/completions" {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[1,0]}]}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestDocumentEmbedRetriesTransientFailures(t *testing.T) {
	srv, calls := flakyServer(t, 2, http.StatusServiceUnavailable)
	c := newTestClient(t, srv.URL, Settings{Dim: 2, MaxRetries: 3, RetryBackoff: time.Millisecond})
	if _, err := c.Embed(context.Background(), llm.KindDocument, []string{"doc"}); err != nil {
		t.Fatalf("Embed: %v", err)
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("calls = %d, want 2 failures + 1 success", got)
	}
}

func TestChatRetriesRateLimit(t *testing.T) {
	srv, calls := flakyServer(t, 1, http.StatusTooManyRequests)
	c := newTestClient(t, srv.URL, Settings{MaxRetries: 1, RetryBackoff: time.Millisecond})
	if _, err := c.Chat(context.Background(), llm.ChatRequest{Messages: []llm.Message{{Role: "user", Content: "hi"}}}); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("calls = %d, want 2", got)
	}
}

func TestRetriesAreBounded(t *testing.T) {
	srv, calls := flakyServer(t, 100, http.StatusBadGateway)
	c := newTestClient(t, srv.URL, Settings{Dim: 2, MaxRetries: 50, RetryBackoff: time.Millisecond, CircuitFailures: -1})
	_, err := c.Embed(context.Background(), llm.KindDocument, []string{"doc"})
	if !llm.IsCode(err, llm.CodeUnavailable) {
		t.Fatalf("err = %v, want %s", err, llm.CodeUnavailable)
	}
	if got := calls.Load(); got != MaxRetriesLimit+1 {
		t.Fatalf("calls = %d, want the clamp %d", got, MaxRetriesLimit+1)
	}
}

func TestQueryEmbedIsNeverRetried(t *testing.T) {
	srv, calls := flakyServer(t, 1, http.StatusServiceUnavailable)
	c := newTestClient(t, srv.URL, Settings{Dim: 2, MaxRetries: 3, RetryBackoff: time.Millisecond})
	if _, err := c.Embed(context.Background(), llm.KindQuery, []string{"q"}); !llm.IsCode(err, llm.CodeUnavailable) {
		t.Fatalf("err = %v, want %s", err, llm.CodeUnavailable)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("calls = %d, want exactly one attempt on the hot path", got)
	}
}

func TestClientErrorsAreNotRetried(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusNotFound} {
		srv, calls := flakyServer(t, 10, status)
		c := newTestClient(t, srv.URL, Settings{Dim: 2, MaxRetries: 3, RetryBackoff: time.Millisecond})
		if _, err := c.Embed(context.Background(), llm.KindDocument, []string{"doc"}); err == nil {
			t.Fatalf("status %d: want an error", status)
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("status %d: calls = %d, want 1", status, got)
		}
	}
}

func TestMalformedResponseIsNotRetried(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`not json`))
	}))
	defer srv.Close()
	c := newTestClient(t, srv.URL, Settings{Dim: 2, MaxRetries: 3, RetryBackoff: time.Millisecond})
	if _, err := c.Embed(context.Background(), llm.KindDocument, []string{"doc"}); !llm.IsCode(err, llm.CodeUnavailable) {
		t.Fatalf("err = %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("calls = %d, want 1", got)
	}
}

func TestCircuitOpensFailsFastAndRecovers(t *testing.T) {
	var healthy atomic.Bool
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if !healthy.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[1,0]}]}`))
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL, Settings{Dim: 2, CircuitFailures: 3, CircuitCooldown: time.Minute})
	now := time.Unix(1_700_000_000, 0)
	c.breaker.now = func() time.Time { return now }

	for i := 0; i < 3; i++ {
		if _, err := c.Embed(context.Background(), llm.KindDocument, []string{"doc"}); err == nil {
			t.Fatalf("call %d: want failure", i)
		}
	}
	before := calls.Load()
	_, err := c.Embed(context.Background(), llm.KindDocument, []string{"doc"})
	if !llm.IsCode(err, llm.CodeUnavailable) || !errors.Is(err, errCircuitOpen) {
		t.Fatalf("open circuit: err = %v", err)
	}
	if calls.Load() != before {
		t.Fatal("open circuit still reached the provider")
	}

	// After the cooldown one trial goes through; success closes the circuit.
	now = now.Add(time.Minute + time.Second)
	healthy.Store(true)
	if _, err := c.Embed(context.Background(), llm.KindDocument, []string{"doc"}); err != nil {
		t.Fatalf("half-open trial: %v", err)
	}
	if _, err := c.Embed(context.Background(), llm.KindDocument, []string{"doc"}); err != nil {
		t.Fatalf("closed circuit: %v", err)
	}
}

func TestCallerDeadlineDoesNotOpenTheCircuit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(100 * time.Millisecond)
		_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[1,0]}]}`))
	}))
	defer srv.Close()
	c := newTestClient(t, srv.URL, Settings{Dim: 2, CircuitFailures: 1})
	for i := 0; i < 3; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
		_, err := c.Embed(ctx, llm.KindQuery, []string{"q"})
		cancel()
		if !llm.IsCode(err, llm.CodeTimeout) {
			t.Fatalf("call %d: err = %v, want %s", i, err, llm.CodeTimeout)
		}
	}
	if _, err := c.Embed(context.Background(), llm.KindQuery, []string{"q"}); err != nil {
		t.Fatalf("hot-path timeouts opened the circuit: %v", err)
	}
}

func TestBackoffIsBoundedAndGrows(t *testing.T) {
	for n := 1; n <= 20; n++ {
		d := backoff(100*time.Millisecond, n)
		if d <= 0 || d > maxRetryBackoff {
			t.Fatalf("backoff(%d) = %s", n, d)
		}
	}
	if backoff(100*time.Millisecond, 1) > 100*time.Millisecond {
		t.Fatal("first wait exceeds the base")
	}
}
