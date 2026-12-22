// Package cache implements the P0 cache tiers. Cache content is never truth:
// every hit is rebuildable from the journal.
package cache

import (
	"context"
	"sync/atomic"
	"time"
)

// Cache is a byte-oriented cache with TTL and prefix deletion. Implementations
// must be safe for concurrent use.
type Cache interface {
	Get(ctx context.Context, key string) ([]byte, bool, error)
	Put(ctx context.Context, key string, value []byte, ttl time.Duration) error
	Delete(ctx context.Context, key string) error
	DeletePrefix(ctx context.Context, prefix string) (int, error)
	Stats() Stats
	Close() error
}

// Stats is a snapshot of cache counters.
type Stats struct {
	Driver  string
	Hits    int64
	Misses  int64
	Sets    int64
	Deletes int64
}

// counters is embedded by every implementation.
type counters struct {
	driver  string
	hits    atomic.Int64
	misses  atomic.Int64
	sets    atomic.Int64
	deletes atomic.Int64
}

func (c *counters) Stats() Stats {
	return Stats{
		Driver:  c.driver,
		Hits:    c.hits.Load(),
		Misses:  c.misses.Load(),
		Sets:    c.sets.Load(),
		Deletes: c.deletes.Load(),
	}
}

// TTL with ±10% jitter so entries do not expire in lockstep.
func jitter(ttl time.Duration) time.Duration {
	if ttl <= 0 {
		return ttl
	}
	// Deterministic-enough spread without a global RNG dependency.
	j := (time.Now().UnixNano() % 21) - 10 // -10..10 percent
	return ttl + time.Duration(int64(ttl)*j/100)
}

// Nop is the cache used when no driver is configured. It always misses and
// never panics; callers log cache=off once at startup.
type Nop struct{ counters }

// NewNop returns a disabled cache.
func NewNop() *Nop {
	return &Nop{counters: counters{driver: "none"}}
}

func (n *Nop) Get(context.Context, string) ([]byte, bool, error) {
	n.misses.Add(1)
	return nil, false, nil
}

func (n *Nop) Put(context.Context, string, []byte, time.Duration) error {
	n.sets.Add(1)
	return nil
}

func (n *Nop) Delete(context.Context, string) error { return nil }

func (n *Nop) DeletePrefix(context.Context, string) (int, error) { return 0, nil }

func (n *Nop) Close() error { return nil }
