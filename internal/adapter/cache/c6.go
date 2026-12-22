package cache

import (
	"context"
	"encoding/json"
	"time"

	"golang.org/x/sync/singleflight"
)

// SemanticTTL is the C6 bound from context-pipeline.md §5: a recall result is
// never reused for longer than 30 minutes, even when the tenant opted in.
const SemanticTTL = 30 * time.Minute

// SemanticCache is C6: the opt-in cache of recall results for a semantically
// normalized query. It stores retrieval output only; the hub never caches a
// generated answer. Entries are epoch-stamped on write and compared on read, so
// a new fact or a forget turns every older entry into a miss.
type SemanticCache struct {
	cache Cache
	ttl   time.Duration
	sf    singleflight.Group
}

// NewSemanticCache builds C6 with the documented 30 minute ceiling; the
// backend applies the ±10% jitter.
func NewSemanticCache(c Cache) *SemanticCache {
	return &SemanticCache{cache: c, ttl: SemanticTTL}
}

// Get returns the cached recall payload when it was written in the given hot
// epoch.
func (s *SemanticCache) Get(ctx context.Context, key string, epochHot int64) ([]byte, bool) {
	if s == nil || s.cache == nil {
		return nil, false
	}
	raw, ok, err := s.cache.Get(ctx, key)
	if err != nil || !ok {
		return nil, false
	}
	var env retrievalEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, false
	}
	if env.Schema != 1 || env.EpochHot != epochHot || len(env.Payload) == 0 {
		return nil, false
	}
	return env.Payload, true
}

// Put stamps the payload with the epoch that produced it.
func (s *SemanticCache) Put(ctx context.Context, key string, epochHot int64, payload []byte) {
	if s == nil || s.cache == nil {
		return
	}
	raw, err := json.Marshal(retrievalEnvelope{Schema: 1, EpochHot: epochHot, Payload: payload})
	if err != nil {
		return
	}
	_ = s.cache.Put(ctx, key, raw, s.ttl)
}

// Fetch returns a cached payload or computes it once per key. A follower may
// lose the race after the leader stored the entry, so the computation is
// re-checked inside the singleflight body.
func (s *SemanticCache) Fetch(ctx context.Context, key string, epochHot int64, fn func(context.Context) ([]byte, error)) ([]byte, bool, error) {
	if payload, ok := s.Get(ctx, key, epochHot); ok {
		return payload, true, nil
	}
	if s == nil || s.cache == nil {
		payload, err := fn(ctx)
		return payload, false, err
	}
	v, err, _ := s.sf.Do(flightKey(key, epochHot), func() (any, error) {
		if payload, ok := s.Get(ctx, key, epochHot); ok {
			return payload, nil
		}
		payload, err := fn(ctx)
		if err != nil {
			return nil, err
		}
		s.Put(ctx, key, epochHot, payload)
		return payload, nil
	})
	if err != nil {
		return nil, false, err
	}
	payload, _ := v.([]byte)
	return payload, false, nil
}
