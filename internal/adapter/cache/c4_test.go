package cache

import (
	"context"
	"github.com/huu-quyet/onemem/internal/domain"
	"testing"
)

func TestExtractionCacheIsEpochStamped(t *testing.T) {
	ctx := context.Background()
	c := NewExtractionCache(NewLRU(0))
	key := domain.ExtractionCacheKey(domain.Scope{TenantID: "t1", UserID: "u1"}, "m1", "v1", "pv1", "abc")

	if _, ok := c.Get(ctx, key, 1); ok {
		t.Fatal("empty cache returned a hit")
	}
	c.Put(ctx, key, 1, []byte(`{"candidates":[]}`))
	if got, ok := c.Get(ctx, key, 1); !ok || string(got) != `{"candidates":[]}` {
		t.Fatalf("hit = %v payload = %s", ok, got)
	}
	// A fact accepted or forgotten bumps the hot epoch; the entry written in
	// the older epoch must read as a miss.
	if _, ok := c.Get(ctx, key, 2); ok {
		t.Fatal("stale epoch returned a hit")
	}
}

func TestExtractionCacheWithoutADriverMisses(t *testing.T) {
	c := NewExtractionCache(nil)
	c.Put(context.Background(), "k", 1, []byte("{}"))
	if _, ok := c.Get(context.Background(), "k", 1); ok {
		t.Fatal("a disabled cache returned a hit")
	}
}
