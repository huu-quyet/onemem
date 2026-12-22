package cache

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"math"
	"strings"
	"sync/atomic"
	"time"

	"github.com/huu-quyet/onemem/internal/domain/llm"
)

// EmbeddingTTL bounds a cached query vector. The key already changes with the
// model, width, prefix template and index version; the TTL only caps memory.
const EmbeddingTTL = 24 * time.Hour

// EmbeddingCache is C5 on the recall path: query vectors keyed by tenant,
// model, width, role, prefix version, index version and the input hash
// (context-pipeline.md §4). A hit skips the provider round trip, which is the
// most expensive part of a cache-cold recall.
type EmbeddingCache struct {
	cache Cache
	ttl   time.Duration
	// processPrefix stands in for the prefix version of an embedder that
	// cannot report one: entries then never outlive this process, so a prefix
	// change on restart can never be served a stale vector.
	processPrefix string

	hits   atomic.Int64
	misses atomic.Int64
}

// EmbeddingStats counts C5 lookups since the cache was built. It is
// metrics-free so tests and the eval harness can read it directly.
type EmbeddingStats struct {
	Hits   int64
	Misses int64
}

// NewEmbeddingCache builds C5 over a backend cache. A nil backend yields a
// pass-through cache that never hits.
func NewEmbeddingCache(c Cache) *EmbeddingCache {
	var nonce [6]byte
	_, _ = rand.Read(nonce[:])
	return &EmbeddingCache{cache: c, ttl: EmbeddingTTL, processPrefix: "proc-" + hex.EncodeToString(nonce[:])}
}

// Stats returns the hit and miss counters.
func (e *EmbeddingCache) Stats() EmbeddingStats {
	if e == nil {
		return EmbeddingStats{}
	}
	return EmbeddingStats{Hits: e.hits.Load(), Misses: e.misses.Load()}
}

// Wrap returns an embedder that serves single query embeddings from C5 for
// one tenant and index version. Document embeddings and batches pass through:
// the worker embeds each fact once and stores the vector itself.
func (e *EmbeddingCache) Wrap(emb llm.Embedder, tenant string, indexVersion int64) llm.Embedder {
	if e == nil || e.cache == nil || emb == nil {
		return emb
	}
	prefix := e.processPrefix
	if pv, ok := emb.(llm.PrefixVersioner); ok {
		if v := pv.PrefixVersion(); v != "" {
			prefix = v
		}
	}
	return &cachedEmbedder{Embedder: emb, c: e, tenant: tenant, indexVersion: indexVersion, prefix: prefix}
}

type cachedEmbedder struct {
	llm.Embedder
	c            *EmbeddingCache
	tenant       string
	indexVersion int64
	prefix       string
}

// QueryTimeout forwards the inner embedder's hot-path deadline, so wrapping
// does not hide it from the retriever.
func (w *cachedEmbedder) QueryTimeout() time.Duration {
	if qt, ok := w.Embedder.(llm.QueryTimeouter); ok {
		return qt.QueryTimeout()
	}
	return 0
}

func (w *cachedEmbedder) Embed(ctx context.Context, kind llm.Kind, texts []string) ([][]float32, error) {
	if kind != llm.KindQuery || len(texts) != 1 {
		return w.Embedder.Embed(ctx, kind, texts)
	}
	sum := sha256.Sum256([]byte(strings.TrimSpace(texts[0])))
	key := EmbeddingKey(w.tenant, w.Model(), w.Dim(), string(kind), w.prefix, w.indexVersion, hex.EncodeToString(sum[:]))
	if raw, ok, err := w.c.cache.Get(ctx, key); err == nil && ok {
		if vec := decodeVector(raw); len(vec) > 0 && (w.Dim() <= 0 || len(vec) == w.Dim()) {
			w.c.hits.Add(1)
			return [][]float32{vec}, nil
		}
	}
	w.c.misses.Add(1)
	vecs, err := w.Embedder.Embed(ctx, kind, texts)
	if err != nil {
		return nil, err
	}
	if len(vecs) == 1 && len(vecs[0]) > 0 {
		// The caller's deadline may already be spent; storing the vector it
		// paid for is still worth it.
		_ = w.c.cache.Put(context.WithoutCancel(ctx), key, encodeVector(vecs[0]), w.c.ttl)
	}
	return vecs, nil
}

func encodeVector(v []float32) []byte {
	out := make([]byte, 4*len(v))
	for i, f := range v {
		binary.LittleEndian.PutUint32(out[4*i:], math.Float32bits(f))
	}
	return out
}

func decodeVector(b []byte) []float32 {
	if len(b) == 0 || len(b)%4 != 0 {
		return nil
	}
	out := make([]float32, len(b)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return out
}
