package cache

import (
	"context"
	"github.com/huu-quyet/onemem/internal/domain"
	"sync"
	"sync/atomic"
	"testing"
)

func TestExtractionCacheIsEpochStamped(t *testing.T) {
	ctx := context.Background()
	c := NewExtractionCache(NewLRU(0))
	key := domain.ExtractionCacheKey(domain.Scope{TenantID: "t1", UserID: "u1"}, "m1", "v1", "abc")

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

func TestExtractionCacheFetchComputesOncePerKey(t *testing.T) {
	ctx := context.Background()
	c := NewExtractionCache(NewLRU(0))
	key := domain.ExtractionCacheKey(domain.Scope{TenantID: "t1", UserID: "u1"}, "m1", "v1", "abc")

	var calls int32
	fn := func(context.Context) ([]byte, error) {
		atomic.AddInt32(&calls, 1)
		return []byte(`{"candidates":[]}`), nil
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, _, err := c.Fetch(ctx, key, 7, fn); err != nil {
				t.Errorf("fetch: %v", err)
			}
		}()
	}
	wg.Wait()
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("compute ran %d times, want 1", got)
	}
	// The entry the leader wrote is reusable afterwards.
	if _, hit, err := c.Fetch(ctx, key, 7, fn); err != nil || !hit {
		t.Fatalf("second fetch hit=%v err=%v", hit, err)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("compute ran %d times after a hit, want 1", got)
	}
}

func TestExtractionCacheNilDriverStillComputes(t *testing.T) {
	ctx := context.Background()
	c := NewExtractionCache(nil)
	payload, hit, err := c.Fetch(ctx, domain.ExtractionCacheKey(domain.Scope{TenantID: "t1", UserID: "u1"}, "m1", "v1", "abc"), 0, func(context.Context) ([]byte, error) {
		return []byte("x"), nil
	})
	if err != nil || hit || string(payload) != "x" {
		t.Fatalf("payload=%s hit=%v err=%v", payload, hit, err)
	}
}
