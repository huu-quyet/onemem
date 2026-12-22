package cache

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"golang.org/x/sync/singleflight"
)

// ExtractionTTL bounds how long one extraction result may be reused. The
// payload is a pure function of the window text and the prompt version, so the
// only reason to expire it is to bound memory; the hot epoch already drops it
// when the fact set changes.
const ExtractionTTL = 24 * time.Hour

// ExtractionCache is C4: the result of one extraction window, keyed by tenant,
// model, prompt version and the hash of the window content. Re-extracting the
// same window (a retried job, an overlapping window after a restart) must not
// pay for the model twice.
//
// Entries are stamped with the hot epoch because the dedupe and novelty tiers
// compare against the live fact set: once a fact is accepted or forgotten, an
// older entry would suppress the wrong candidate, so it must read as a miss.
type ExtractionCache struct {
	cache Cache
	ttl   time.Duration
	sf    singleflight.Group
}

// NewExtractionCache builds C4 over any driver. A nil cache returns a disabled
// cache rather than panicking, so a hub with caching off still extracts.
func NewExtractionCache(c Cache) *ExtractionCache {
	if c == nil {
		c = NewNop()
	}
	return &ExtractionCache{cache: c, ttl: ExtractionTTL}
}

// extractionEnvelope carries the epoch the payload was produced in so a stale
// entry is told apart from a fresh one without trusting the clock.
type extractionEnvelope struct {
	Schema   int             `json:"schema"`
	EpochHot int64           `json:"epoch_hot"`
	Payload  json.RawMessage `json:"payload"`
}

// Get returns the cached payload when it was written in the given hot epoch.
func (c *ExtractionCache) Get(ctx context.Context, key string, epochHot int64) ([]byte, bool) {
	raw, ok, err := c.cache.Get(ctx, key)
	if err != nil || !ok {
		return nil, false
	}
	var env extractionEnvelope
	if err := json.Unmarshal(raw, &env); err != nil || env.Schema != 1 || env.EpochHot != epochHot {
		return nil, false
	}
	return env.Payload, true
}

// Put stamps the payload with the epoch that produced it.
func (c *ExtractionCache) Put(ctx context.Context, key string, epochHot int64, payload []byte) {
	env := extractionEnvelope{Schema: 1, EpochHot: epochHot, Payload: payload}
	raw, err := json.Marshal(env)
	if err != nil {
		return
	}
	_ = c.cache.Put(ctx, key, raw, c.ttl)
}

// Fetch returns a cached payload or computes it once per key. A follower that
// raced the leader re-reads the cache before calling fn itself, so two workers
// claiming the same window run one extraction, not two.
func (c *ExtractionCache) Fetch(ctx context.Context, key string, epochHot int64, fn func(context.Context) ([]byte, error)) ([]byte, bool, error) {
	if v, ok := c.Get(ctx, key, epochHot); ok {
		return v, true, nil
	}
	v, err, _ := c.sf.Do(key, func() (any, error) {
		if v, ok := c.Get(ctx, key, epochHot); ok {
			return cachedPayload{payload: v, hit: true}, nil
		}
		payload, err := fn(ctx)
		if err != nil {
			return nil, err
		}
		c.Put(ctx, key, epochHot, payload)
		return cachedPayload{payload: payload}, nil
	})
	if err != nil {
		return nil, false, err
	}
	res, ok := v.(cachedPayload)
	if !ok {
		return nil, false, fmt.Errorf("cache: unexpected C4 payload type %T", v)
	}
	return res.payload, res.hit, nil
}

// Invalidate drops one entry. Extraction payloads are content-addressed, so a
// caller normally relies on the epoch instead; this exists for tests and for an
// operator who must purge a tenant prefix.
func (c *ExtractionCache) Invalidate(ctx context.Context, key string) {
	_ = c.cache.Delete(ctx, key)
}

// cachedPayload distinguishes a follower's cache hit from the leader's compute
// inside the singleflight result.
type cachedPayload struct {
	payload []byte
	hit     bool
}
