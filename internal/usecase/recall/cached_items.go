package recall

import (
	"context"
	"encoding/json"
	"strconv"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/domain/tokens"
	"github.com/huu-quyet/onemem/internal/usecase/assemble"
)

// Caches are the layers recall reuses between requests. Each is optional.
// Entries are stamped with the epoch that produced them, so a write turns every
// older entry into a miss.
type Caches struct {
	// Cold is C2: rendered skill, procedure and profile blocks.
	Cold ColdCache
	// Items is C3: the fused items of one exact query.
	Items ItemCache
	// Embeddings is C5: query vectors.
	Embeddings EmbeddingCache
	// Semantic is C6: longer-lived results, used only by tenants that opt in.
	Semantic SemanticCache
}

type ColdCache interface {
	Render(ctx context.Context, key string, render func(context.Context) ([]assemble.Block, error)) (blocks []assemble.Block, hit bool, err error)
}

type ItemCache interface {
	Fetch(ctx context.Context, key string, epochHot int64, compute func(context.Context) ([]byte, error)) (payload []byte, hit bool, err error)
}

type EmbeddingCache interface {
	Wrap(emb llm.Embedder, tenant string, indexVersion int64) llm.Embedder
}

type SemanticCache interface {
	Get(ctx context.Context, key string, epochHot int64) ([]byte, bool)
	Put(ctx context.Context, key string, epochHot int64, payload []byte)
}

// fusedItems is the C3 and C6 payload. The profile is read separately and never
// cached here.
type fusedItems struct {
	Items    []Item   `json:"items"`
	Degraded []string `json:"degraded,omitempty"`
}

// layer names the cache that answered; empty means retrieval ran.
type layer string

const (
	layerCold     layer = "c2"
	layerItems    layer = "c3"
	layerSemantic layer = "c6"
)

func (s *Service) semanticOn(pol policy.Policy) bool {
	return s.Caches.Semantic != nil && pol.Retrieval.C6 != nil && pol.Retrieval.C6.Enabled
}

func (s *Service) cacheStatus(from layer, pol policy.Policy) (retrieval, semantic string) {
	retrieval = CacheOff
	switch {
	case from == layerItems:
		retrieval = CacheHit
	case s.Caches.Items != nil:
		retrieval = CacheMiss
	}
	if s.semanticOn(pol) {
		semantic = CacheMiss
		if from == layerSemantic {
			semantic = CacheHit
		}
	}
	return retrieval, semantic
}

func (s *Service) observeHit(from layer) {
	if from != "" && s.OnCacheHit != nil {
		s.OnCacheHit(string(from))
	}
}

// items returns the fused items, from C6 or C3 when the hot epoch still
// matches. C6 is read first because it outlives C3. Both are keyed on the query
// the caller sent, so a hit never pays for a rewrite.
func (s *Service) items(ctx context.Context, snap snapshot, p plan) (fusedItems, layer, error) {
	scope := snap.scope
	hash := queryHash(p.query.Text, scope, snap.indexVersion)
	semantic := s.semanticOn(snap.policy.Policy)
	semanticKey := domain.SemanticCacheKey(scope, hash, snap.indexVersion, p.filters, snap.policy.Version)
	if semantic {
		if payload, ok := s.Caches.Semantic.Get(ctx, semanticKey, snap.epochHot); ok {
			var got fusedItems
			if json.Unmarshal(payload, &got) == nil {
				return got, layerSemantic, nil
			}
		}
	}

	key := domain.RetrievalCacheKey(scope, hash, snap.indexVersion, p.filters, snap.policy.Version)
	payload, hit, err := s.fetch(ctx, key, snap.epochHot, func(ctx context.Context) ([]byte, error) {
		got, err := s.retrieve(ctx, snap, p)
		if err != nil {
			return nil, err
		}
		return json.Marshal(got)
	})
	if err != nil {
		return fusedItems{}, "", err
	}
	var got fusedItems
	if err := json.Unmarshal(payload, &got); err != nil {
		return fusedItems{}, "", err
	}
	if hit {
		return got, layerItems, nil
	}
	if semantic {
		s.Caches.Semantic.Put(ctx, semanticKey, snap.epochHot, payload)
	}
	return got, "", nil
}

// fetch goes through C3. Without it, identical requests in flight still share
// one computation, so a burst does not serialize on the store. The epoch is part
// of the flight key: a request that saw a newer write must not join a
// computation started before it.
func (s *Service) fetch(ctx context.Context, key string, epochHot int64, compute func(context.Context) ([]byte, error)) ([]byte, bool, error) {
	if s.Caches.Items != nil {
		return s.Caches.Items.Fetch(ctx, key, epochHot, compute)
	}
	v, err, _ := s.flights.Do(key+"\x00e:"+strconv.FormatInt(epochHot, 10), func() (any, error) {
		return compute(ctx)
	})
	if err != nil {
		return nil, false, err
	}
	payload, _ := v.([]byte)
	return payload, false, nil
}

// retrieve runs the retrieval pipeline. It only runs on a cache miss, so a
// cached answer never charges the rewrite budget.
func (s *Service) retrieve(ctx context.Context, snap snapshot, p plan) (fusedItems, error) {
	var got fusedItems
	if !p.facts {
		return got, nil
	}
	q := p.query
	if s.Rewriter != nil {
		q.Text = s.Rewriter.Rewrite(ctx, snap.scope.TenantID, q.Text, snap.policy.Policy.Retrieval.Rewrite)
	}
	retriever := s.Retriever
	retriever.Embedder = snap.embedder
	res, err := retriever.Recall(ctx, snap.scope, q, snap.policy.Policy)
	if err != nil {
		return got, err
	}
	got.Degraded = res.Degraded
	for _, it := range res.Items {
		got.Items = append(got.Items, Item{
			ID: it.ID, Kind: it.Kind, Content: it.Content, Score: it.Score, Confidence: it.Confidence,
			ValidFrom: it.ValidFrom, ValidTo: it.ValidTo, EventIDs: it.Provenance, Tokens: tokens.Estimate(it.Content),
		})
	}
	return got, nil
}
