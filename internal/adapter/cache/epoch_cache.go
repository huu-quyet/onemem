package cache

import (
	"context"
	"encoding/json"
	"time"
)

// How long an entry may be reused while its epoch still matches. The backend
// adds ±10% jitter.
const (
	RetrievalTTL  = 10 * time.Minute
	SemanticTTL   = 30 * time.Minute
	ExtractionTTL = 24 * time.Hour
)

// EpochCache stores payloads stamped with the hot epoch they were computed in.
// An entry of another epoch reads as a miss, so a write or a forget makes every
// older entry of its user unreachable without touching the store.
type EpochCache struct {
	cache Cache
	ttl   time.Duration
}

// NewRetrievalCache is C3: the fused items of one query.
func NewRetrievalCache(c Cache) *EpochCache { return newEpochCache(c, RetrievalTTL) }

// NewSemanticCache is C6: longer-lived recall results of tenants that opt in.
func NewSemanticCache(c Cache) *EpochCache { return newEpochCache(c, SemanticTTL) }

// NewExtractionCache is C4: the result of one extraction window. The epoch
// matters here because dedupe and novelty compare with the live facts.
func NewExtractionCache(c Cache) *EpochCache { return newEpochCache(c, ExtractionTTL) }

func newEpochCache(c Cache, ttl time.Duration) *EpochCache {
	if c == nil {
		c = NewNop()
	}
	return &EpochCache{cache: c, ttl: ttl}
}

type epochEnvelope struct {
	Schema   int             `json:"schema"`
	EpochHot int64           `json:"epoch_hot"`
	Payload  json.RawMessage `json:"payload"`
}

// Get returns the payload when it was written in the given hot epoch.
func (c *EpochCache) Get(ctx context.Context, key string, epochHot int64) ([]byte, bool) {
	raw, ok, err := c.cache.Get(ctx, key)
	if err != nil || !ok {
		return nil, false
	}
	var env epochEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, false
	}
	if env.Schema != 1 || env.EpochHot != epochHot || len(env.Payload) == 0 {
		return nil, false
	}
	return env.Payload, true
}

// Put stores a JSON payload. A failed write only costs a later miss.
func (c *EpochCache) Put(ctx context.Context, key string, epochHot int64, payload []byte) {
	raw, err := json.Marshal(epochEnvelope{Schema: 1, EpochHot: epochHot, Payload: payload})
	if err != nil {
		return
	}
	_ = c.cache.Put(ctx, key, raw, c.ttl)
}
