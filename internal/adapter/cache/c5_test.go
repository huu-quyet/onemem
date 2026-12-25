package cache

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain/llm"
)

type countingEmbedder struct {
	calls   atomic.Int32
	prefix  string
	timeout time.Duration
}

func (e *countingEmbedder) Model() string { return "fake" }
func (e *countingEmbedder) Dim() int      { return 3 }
func (e *countingEmbedder) Embed(_ context.Context, _ llm.Kind, texts []string) ([][]float32, error) {
	e.calls.Add(1)
	out := make([][]float32, len(texts))
	for i, t := range texts {
		out[i] = []float32{float32(len(t)), 1, 0}
	}
	return out, nil
}

type versionedEmbedder struct{ *countingEmbedder }

func (e versionedEmbedder) PrefixVersion() string       { return e.prefix }
func (e versionedEmbedder) QueryTimeout() time.Duration { return e.timeout }

func TestEmbeddingCacheServesRepeatedQueries(t *testing.T) {
	c5 := NewEmbeddingCache(NewLRU(100))
	inner := &countingEmbedder{}
	emb := c5.Wrap(inner, "tenant-a", 7)
	ctx := context.Background()

	first, err := emb.Embed(ctx, llm.KindQuery, []string{"which database?"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := emb.Embed(ctx, llm.KindQuery, []string{"  which database?  "})
	if err != nil {
		t.Fatal(err)
	}
	if inner.calls.Load() != 1 {
		t.Fatalf("provider calls = %d, want 1", inner.calls.Load())
	}
	if first[0][0] != second[0][0] || len(second[0]) != 3 {
		t.Fatalf("cached vector %v differs from %v", second[0], first[0])
	}
	if st := c5.Stats(); st.Hits != 1 || st.Misses != 1 {
		t.Fatalf("stats = %+v, want 1 hit 1 miss", st)
	}
}

func TestEmbeddingCacheKeySeparatesTenantIndexVersionAndPrefix(t *testing.T) {
	backend := NewLRU(100)
	c5 := NewEmbeddingCache(backend)
	inner := &countingEmbedder{prefix: "p1"}
	ctx := context.Background()
	q := []string{"q"}

	for _, emb := range []llm.Embedder{
		c5.Wrap(versionedEmbedder{inner}, "tenant-a", 1),
		c5.Wrap(versionedEmbedder{inner}, "tenant-b", 1), // other tenant
		c5.Wrap(versionedEmbedder{inner}, "tenant-a", 2), // index rebuilt
	} {
		if _, err := emb.Embed(ctx, llm.KindQuery, q); err != nil {
			t.Fatal(err)
		}
	}
	inner.prefix = "p2" // a prefix template change must miss too
	if _, err := c5.Wrap(versionedEmbedder{inner}, "tenant-a", 1).Embed(ctx, llm.KindQuery, q); err != nil {
		t.Fatal(err)
	}
	if got := inner.calls.Load(); got != 4 {
		t.Fatalf("provider calls = %d, want 4 distinct keys", got)
	}
	if st := c5.Stats(); st.Hits != 0 || st.Misses != 4 {
		t.Fatalf("stats = %+v", st)
	}
}

func TestEmbeddingCachePassesDocumentsAndBatchesThrough(t *testing.T) {
	c5 := NewEmbeddingCache(NewLRU(100))
	inner := &countingEmbedder{}
	emb := c5.Wrap(inner, "t", 1)
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if _, err := emb.Embed(ctx, llm.KindDocument, []string{"doc"}); err != nil {
			t.Fatal(err)
		}
		if _, err := emb.Embed(ctx, llm.KindQuery, []string{"a", "b"}); err != nil {
			t.Fatal(err)
		}
	}
	if inner.calls.Load() != 4 {
		t.Fatalf("provider calls = %d, want every call to pass through", inner.calls.Load())
	}
	if st := c5.Stats(); st.Hits+st.Misses != 0 {
		t.Fatalf("pass-through calls were counted: %+v", st)
	}
}

func TestEmbeddingCacheWithoutPrefixVersionStaysInProcess(t *testing.T) {
	backend := NewLRU(100)
	inner := &countingEmbedder{}
	ctx := context.Background()
	if _, err := NewEmbeddingCache(backend).Wrap(inner, "t", 1).Embed(ctx, llm.KindQuery, []string{"q"}); err != nil {
		t.Fatal(err)
	}
	// A new process (new cache instance over the same persistent backend)
	// cannot prove the prefix template is unchanged, so it must miss.
	if _, err := NewEmbeddingCache(backend).Wrap(inner, "t", 1).Embed(ctx, llm.KindQuery, []string{"q"}); err != nil {
		t.Fatal(err)
	}
	if inner.calls.Load() != 2 {
		t.Fatalf("provider calls = %d, want 2", inner.calls.Load())
	}
}

func TestEmbeddingCacheForwardsQueryTimeoutAndNilSafety(t *testing.T) {
	inner := &countingEmbedder{timeout: 120 * time.Millisecond}
	emb := NewEmbeddingCache(NewLRU(10)).Wrap(versionedEmbedder{inner}, "t", 1)
	qt, ok := emb.(llm.QueryTimeouter)
	if !ok || qt.QueryTimeout() != 120*time.Millisecond {
		t.Fatalf("wrapper hid the query timeout")
	}
	var nilCache *EmbeddingCache
	if got := nilCache.Wrap(inner, "t", 1); got != llm.Embedder(inner) {
		t.Fatal("nil cache must return the embedder unchanged")
	}
	if got := NewEmbeddingCache(nil).Wrap(nil, "t", 1); got != nil {
		t.Fatal("nil embedder must stay nil")
	}
}
