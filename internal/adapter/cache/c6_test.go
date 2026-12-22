package cache

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
)

type recordingCache struct {
	values map[string][]byte
	ttls   map[string]time.Duration
}

func newRecordingCache() *recordingCache {
	return &recordingCache{values: map[string][]byte{}, ttls: map[string]time.Duration{}}
}

func (c *recordingCache) Get(_ context.Context, key string) ([]byte, bool, error) {
	v, ok := c.values[key]
	return v, ok, nil
}

func (c *recordingCache) Put(_ context.Context, key string, value []byte, ttl time.Duration) error {
	c.values[key] = append([]byte(nil), value...)
	c.ttls[key] = ttl
	return nil
}

func (c *recordingCache) Delete(_ context.Context, key string) error {
	delete(c.values, key)
	return nil
}

func (c *recordingCache) DeletePrefix(_ context.Context, prefix string) (int, error) {
	n := 0
	for key := range c.values {
		if strings.HasPrefix(key, prefix) {
			delete(c.values, key)
			n++
		}
	}
	return n, nil
}

func (c *recordingCache) Stats() Stats { return Stats{Driver: "recording"} }
func (c *recordingCache) Close() error { return nil }

func semanticKey(user string) string {
	return domain.SemanticCacheKey(domain.Scope{TenantID: "acme", UserID: user, AgentID: "claude-code"}, "qh", "7", "f", "v1")
}

func TestSemanticCacheNeverServesAnotherUser(t *testing.T) {
	c := NewSemanticCache(NewLRU(8))
	ctx := context.Background()
	alice := semanticKey("alice")
	bob := semanticKey("bob")
	c.Put(ctx, alice, 1, []byte(`{"items":[1]}`))
	if _, ok := c.Get(ctx, bob, 1); ok {
		t.Fatal("user B hit user A's entry")
	}
	if _, ok := c.Get(ctx, alice, 1); !ok {
		t.Fatal("owner miss")
	}
}

func TestSemanticCacheRoundTrip(t *testing.T) {
	c := NewSemanticCache(newRecordingCache())
	ctx := context.Background()
	key := semanticKey("alice")
	if _, ok := c.Get(ctx, key, 1); ok {
		t.Fatal("empty cache must miss")
	}
	c.Put(ctx, key, 1, []byte(`{"items":[]}`))
	got, ok := c.Get(ctx, key, 1)
	if !ok || string(got) != `{"items":[]}` {
		t.Fatalf("hit = %v payload = %s", ok, got)
	}
	if _, ok := c.Get(ctx, key, 2); ok {
		t.Fatal("a new hot epoch must invalidate the entry")
	}
}

func TestSemanticCacheUsesThirtyMinuteTTL(t *testing.T) {
	backend := newRecordingCache()
	c := NewSemanticCache(backend)
	key := semanticKey("alice")
	c.Put(context.Background(), key, 1, []byte(`{}`))
	if ttl := backend.ttls[key]; ttl != SemanticTTL || ttl > 30*time.Minute {
		t.Fatalf("ttl = %v, want %v", ttl, SemanticTTL)
	}
}

func TestSemanticCacheFetchCoalesces(t *testing.T) {
	c := NewSemanticCache(newRecordingCache())
	ctx := context.Background()
	key := semanticKey("alice")
	calls := 0
	fn := func(context.Context) ([]byte, error) {
		calls++
		return []byte(`{"items":[1]}`), nil
	}
	if _, hit, err := c.Fetch(ctx, key, 1, fn); err != nil || hit || calls != 1 {
		t.Fatalf("first fetch hit=%v calls=%d err=%v", hit, calls, err)
	}
	if _, hit, err := c.Fetch(ctx, key, 1, fn); err != nil || !hit || calls != 1 {
		t.Fatalf("second fetch hit=%v calls=%d err=%v", hit, calls, err)
	}
}

func TestSemanticCacheForgetPrefixEvictsOnlyThatUser(t *testing.T) {
	backend := NewLRU(64)
	c := NewSemanticCache(backend)
	ctx := context.Background()
	alice := semanticKey("alice")
	bob := semanticKey("bob")
	c.Put(ctx, alice, 1, []byte(`{"items":[1]}`))
	c.Put(ctx, bob, 1, []byte(`{"items":[2]}`))
	if _, err := backend.DeletePrefix(ctx, "t:acme:u:alice:"); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Get(ctx, alice, 1); ok {
		t.Fatal("deleted user still hits")
	}
	if _, ok := c.Get(ctx, bob, 1); !ok {
		t.Fatal("other user was evicted")
	}
}
