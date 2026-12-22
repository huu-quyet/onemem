package cache

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"golang.org/x/sync/singleflight"
)

// RetrievalCache is C3: a query result keyed by tenant, user, query hash, index
// version, filters and policy version. Results are epoch-stamped on write and
// compared on read, so any fact or session write turns every older entry into a
// miss without touching the store.
type RetrievalCache struct {
	cache Cache
	ttl   time.Duration
	sf    singleflight.Group
}

// NewRetrievalCache builds the C3 cache with the documented 10 minute TTL; the
// backend applies the ±10% jitter.
func NewRetrievalCache(c Cache) *RetrievalCache {
	return &RetrievalCache{cache: c, ttl: 10 * time.Minute}
}

type retrievalEnvelope struct {
	Schema   int             `json:"schema"`
	EpochHot int64           `json:"epoch_hot"`
	Payload  json.RawMessage `json:"payload"`
}

// Get returns the cached payload when it was written in the given hot epoch.
func (r *RetrievalCache) Get(ctx context.Context, key string, epochHot int64) ([]byte, bool) {
	if r == nil || r.cache == nil {
		return nil, false
	}
	raw, ok, err := r.cache.Get(ctx, key)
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
func (r *RetrievalCache) Put(ctx context.Context, key string, epochHot int64, payload []byte) {
	if r == nil || r.cache == nil {
		return
	}
	raw, err := json.Marshal(retrievalEnvelope{Schema: 1, EpochHot: epochHot, Payload: payload})
	if err != nil {
		return
	}
	_ = r.cache.Put(ctx, key, raw, r.ttl)
}

// Fetch returns a cached payload or computes it once per key. Concurrent misses
// on the same key share one computation; the hit flag reports a cache hit.
func (r *RetrievalCache) Fetch(ctx context.Context, key string, epochHot int64, fn func(context.Context) ([]byte, error)) ([]byte, bool, error) {
	if payload, ok := r.Get(ctx, key, epochHot); ok {
		return payload, true, nil
	}
	if r == nil || r.cache == nil {
		payload, err := fn(ctx)
		return payload, false, err
	}
	// The flight key carries the epoch: a request that saw a newer epoch must
	// not join a leader still computing from the older one, or it would be
	// served results from before its own write.
	v, err, _ := r.sf.Do(flightKey(key, epochHot), func() (any, error) {
		// A follower may still win the race after the leader stored the
		// entry; re-checking keeps the computation single per epoch.
		if payload, ok := r.Get(ctx, key, epochHot); ok {
			return payload, nil
		}
		payload, err := fn(ctx)
		if err != nil {
			return nil, err
		}
		r.Put(ctx, key, epochHot, payload)
		return payload, nil
	})
	if err != nil {
		return nil, false, err
	}
	payload, _ := v.([]byte)
	return payload, false, nil
}

// flightKey scopes a singleflight computation to one cache key and one hot
// epoch, so concurrent requests share work only when they would accept the
// same cached result.
func flightKey(key string, epochHot int64) string {
	return key + "\x00e:" + strconv.FormatInt(epochHot, 10)
}
