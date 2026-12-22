package llm

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type memoStub struct {
	calls   atomic.Int32
	err     error
	delay   time.Duration
	timeout time.Duration
}

func (s *memoStub) Model() string { return "memo-stub" }
func (s *memoStub) Dim() int      { return 2 }
func (s *memoStub) QueryTimeout() time.Duration {
	return s.timeout
}
func (s *memoStub) Embed(ctx context.Context, _ Kind, texts []string) ([][]float32, error) {
	s.calls.Add(1)
	if s.delay > 0 {
		select {
		case <-time.After(s.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if s.err != nil {
		return nil, s.err
	}
	out := make([][]float32, len(texts))
	for i := range texts {
		out[i] = []float32{float32(len(texts[i])), 1}
	}
	return out, nil
}

func TestQueryMemoEmbedsEachQueryOnce(t *testing.T) {
	stub := &memoStub{}
	memo := NewQueryMemo(stub)
	ctx := context.Background()
	first, err := memo.Embed(ctx, KindQuery, []string{"deploy freeze"})
	if err != nil {
		t.Fatal(err)
	}
	first[0][0] = -1 // a caller mutating its copy must not affect the next one
	second, err := memo.Embed(ctx, KindQuery, []string{"deploy freeze"})
	if err != nil {
		t.Fatal(err)
	}
	if stub.calls.Load() != 1 {
		t.Fatalf("provider calls = %d, want 1", stub.calls.Load())
	}
	if second[0][0] != float32(len("deploy freeze")) {
		t.Fatalf("second caller saw a mutated vector: %v", second[0])
	}
	if _, err := memo.Embed(ctx, KindQuery, []string{"another query"}); err != nil {
		t.Fatal(err)
	}
	if stub.calls.Load() != 2 {
		t.Fatalf("a different text must be embedded, calls = %d", stub.calls.Load())
	}
}

func TestQueryMemoPassesDocumentsAndBatchesThrough(t *testing.T) {
	stub := &memoStub{}
	memo := NewQueryMemo(stub)
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if _, err := memo.Embed(ctx, KindDocument, []string{"doc"}); err != nil {
			t.Fatal(err)
		}
		if _, err := memo.Embed(ctx, KindQuery, []string{"a", "b"}); err != nil {
			t.Fatal(err)
		}
	}
	if stub.calls.Load() != 4 {
		t.Fatalf("calls = %d, want 4 (documents and batches are not memoized)", stub.calls.Load())
	}
}

// TestQueryMemoSharesAFailure: the request already waited once; a second
// caller gets the same error instead of a second provider wait.
func TestQueryMemoSharesAFailure(t *testing.T) {
	stub := &memoStub{delay: 200 * time.Millisecond}
	memo := NewQueryMemo(stub)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	_, err := memo.Embed(ctx, KindQuery, []string{"slow"})
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("first err = %v, want deadline exceeded", err)
	}
	start := time.Now()
	_, err2 := memo.Embed(context.Background(), KindQuery, []string{"slow"})
	if !errors.Is(err2, context.DeadlineExceeded) {
		t.Fatalf("second err = %v, want the memoized deadline error", err2)
	}
	if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
		t.Fatalf("second caller waited %v; the memo must answer immediately", elapsed)
	}
	if stub.calls.Load() != 1 {
		t.Fatalf("provider calls = %d, want 1", stub.calls.Load())
	}
}

func TestQueryMemoConcurrentCallersShareOneCall(t *testing.T) {
	stub := &memoStub{delay: 30 * time.Millisecond}
	memo := NewQueryMemo(stub)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := memo.Embed(context.Background(), KindQuery, []string{"same"}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if stub.calls.Load() != 1 {
		t.Fatalf("provider calls = %d, want 1", stub.calls.Load())
	}
}

func TestQueryMemoForwardsAndNilSafety(t *testing.T) {
	if NewQueryMemo(nil) != nil {
		t.Fatal("a nil embedder must stay nil")
	}
	memo := NewQueryMemo(&memoStub{timeout: 75 * time.Millisecond})
	qt, ok := memo.(QueryTimeouter)
	if !ok || qt.QueryTimeout() != 75*time.Millisecond {
		t.Fatal("QueryTimeout not forwarded")
	}
	if memo.Model() != "memo-stub" || memo.Dim() != 2 {
		t.Fatal("Model/Dim not forwarded")
	}
}
