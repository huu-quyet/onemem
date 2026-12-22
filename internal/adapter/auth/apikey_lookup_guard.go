package auth

import (
	"context"
	"sync"
	"time"
)

const (
	// negativePrefixTTL is how long an unknown key prefix is answered from
	// memory. It only ever caches "no such token", never an accepted key, so
	// revocation and expiry are unaffected; a token minted with a prefix that
	// was probed in the last TTL waits at most this long.
	negativePrefixTTL = 30 * time.Second
	// negativePrefixMax bounds the cache. When full and nothing has expired the
	// cache is reset, which keeps memory constant under a random-prefix flood.
	negativePrefixMax = 4096
	// maxConcurrentKeyLookups caps how many database lookups key
	// authentication runs at once, so a flood of random keys can hold at most
	// this many pool connections and never starve memory traffic.
	maxConcurrentKeyLookups = 2
)

// negativePrefixCache remembers key prefixes the directory did not know.
type negativePrefixCache struct {
	mu      sync.Mutex
	now     func() time.Time
	ttl     time.Duration
	max     int
	entries map[string]time.Time
}

func newNegativePrefixCache(now func() time.Time) *negativePrefixCache {
	return &negativePrefixCache{
		now:     now,
		ttl:     negativePrefixTTL,
		max:     negativePrefixMax,
		entries: make(map[string]time.Time),
	}
}

// has reports whether prefix was recently looked up and not found.
func (c *negativePrefixCache) has(prefix string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	exp, ok := c.entries[prefix]
	if !ok {
		return false
	}
	if !c.now().Before(exp) {
		delete(c.entries, prefix)
		return false
	}
	return true
}

// add records an unknown prefix.
func (c *negativePrefixCache) add(prefix string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if len(c.entries) >= c.max {
		for p, exp := range c.entries {
			if !now.Before(exp) {
				delete(c.entries, p)
			}
		}
		if len(c.entries) >= c.max {
			c.entries = make(map[string]time.Time)
		}
	}
	c.entries[prefix] = now.Add(c.ttl)
}

// lookupGate is a counting semaphore around directory lookups.
type lookupGate chan struct{}

func newLookupGate(n int) lookupGate { return make(lookupGate, n) }

// acquire waits for a slot or the request's cancellation.
func (g lookupGate) acquire(ctx context.Context) error {
	select {
	case g <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g lookupGate) release() { <-g }
