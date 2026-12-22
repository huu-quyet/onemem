package llm

import (
	"context"
	"sync"
	"time"
)

// NewQueryMemo wraps an embedder for the life of one request so that each
// distinct query text is embedded at most once. Recall needs the query vector
// twice — for the fused retrieval and for the skill/procedure registry — and
// before this wrapper it paid two provider round trips in series.
//
// Only single-text query embeddings are memoized; documents and batches pass
// through. The outcome is memoized whether it is a vector or an error: when the
// first caller's deadline expired, a later caller in the same request gets the
// same degrade code instead of paying a second wait. Concurrent callers for the
// same text share one call. A nil embedder yields nil, so "no embedder
// configured" stays detectable with a plain nil check.
func NewQueryMemo(emb Embedder) Embedder {
	if emb == nil {
		return nil
	}
	return &queryMemo{Embedder: emb, entries: map[string]*memoEntry{}}
}

type queryMemo struct {
	Embedder
	mu      sync.Mutex
	entries map[string]*memoEntry
}

type memoEntry struct {
	done chan struct{}
	vec  []float32
	err  error
}

// QueryTimeout forwards the inner embedder's hot-path deadline.
func (m *queryMemo) QueryTimeout() time.Duration {
	if qt, ok := m.Embedder.(QueryTimeouter); ok {
		return qt.QueryTimeout()
	}
	return 0
}

// PrefixVersion forwards the inner embedder's prefix fingerprint.
func (m *queryMemo) PrefixVersion() string {
	if pv, ok := m.Embedder.(PrefixVersioner); ok {
		return pv.PrefixVersion()
	}
	return ""
}

// Embed implements Embedder.
func (m *queryMemo) Embed(ctx context.Context, kind Kind, texts []string) ([][]float32, error) {
	if kind != KindQuery || len(texts) != 1 {
		return m.Embedder.Embed(ctx, kind, texts)
	}
	m.mu.Lock()
	entry, ok := m.entries[texts[0]]
	if !ok {
		entry = &memoEntry{done: make(chan struct{})}
		m.entries[texts[0]] = entry
	}
	m.mu.Unlock()

	if ok {
		select {
		case <-entry.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	} else {
		func() {
			// Closing in a defer releases waiters even if the provider panics.
			defer close(entry.done)
			vecs, err := m.Embedder.Embed(ctx, kind, texts)
			if err == nil && len(vecs) == 1 {
				entry.vec = vecs[0]
			}
			entry.err = err
		}()
	}
	if entry.err != nil {
		return nil, entry.err
	}
	if entry.vec == nil {
		return [][]float32{}, nil
	}
	// Each caller gets its own copy: a caller that normalizes or truncates in
	// place must not change the vector another caller reads.
	out := make([]float32, len(entry.vec))
	copy(out, entry.vec)
	return [][]float32{out}, nil
}
