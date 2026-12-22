package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain/identity"
)

// countingDir counts token lookups and the highest number running at once.
type countingDir struct {
	fakeDir
	delay    time.Duration
	calls    atomic.Int64
	inFlight atomic.Int64
	peak     atomic.Int64
}

func (d *countingDir) TokenByPrefix(ctx context.Context, prefix string) (identity.Token, error) {
	d.calls.Add(1)
	n := d.inFlight.Add(1)
	defer d.inFlight.Add(-1)
	for {
		peak := d.peak.Load()
		if n <= peak || d.peak.CompareAndSwap(peak, n) {
			break
		}
	}
	if d.delay > 0 {
		time.Sleep(d.delay)
	}
	return d.fakeDir.TokenByPrefix(ctx, prefix)
}

func randomKey(t *testing.T) string {
	t.Helper()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "om_" + base64.RawURLEncoding.EncodeToString(b)
}

// TestAPIKeyNegativeCacheSkipsRepeatedUnknownPrefix keeps a replayed invalid
// key from reaching the database more than once per TTL window.
func TestAPIKeyNegativeCacheSkipsRepeatedUnknownPrefix(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	dir := &countingDir{}
	a, err := newAPIKey(dir, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	bad := randomKey(t)
	for i := 0; i < 50; i++ {
		if code := codeOf(t, authErrOf(a.Authenticate(context.Background(), request(t, bad)))); code != "unauthenticated" {
			t.Fatalf("attempt %d: code = %s", i, code)
		}
	}
	if got := dir.calls.Load(); got != 1 {
		t.Fatalf("lookups = %d, want 1 while the prefix is negatively cached", got)
	}

	now = now.Add(negativePrefixTTL)
	_, _ = a.Authenticate(context.Background(), request(t, bad))
	if got := dir.calls.Load(); got != 2 {
		t.Fatalf("lookups = %d, want 2 after the negative entry expired", got)
	}
}

// TestAPIKeyNegativeCacheNeverHidesAValidToken proves only "not found" is
// cached: a wrong secret on a known prefix still reaches the directory, and a
// valid key keeps working after it.
func TestAPIKeyNegativeCacheNeverHidesAValidToken(t *testing.T) {
	raw := "om_abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG"
	sum := sha256.Sum256([]byte(raw))
	dir := &countingDir{fakeDir: fakeDir{tokens: map[string]identity.Token{
		raw[:APIKeyPrefixLen]: {ID: "t1", TenantID: "tenant-1", UserID: "user-1", Hash: sum[:]},
	}}}
	a, err := newAPIKey(dir, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Authenticate(context.Background(), request(t, raw[:APIKeyPrefixLen]+"wrong-secret-wrong-secret")); err == nil {
		t.Fatal("wrong secret accepted")
	}
	if _, err := a.Authenticate(context.Background(), request(t, raw)); err != nil {
		t.Fatalf("valid key rejected after a failed attempt on its prefix: %v", err)
	}
	if got := dir.calls.Load(); got != 2 {
		t.Fatalf("lookups = %d, want 2 (known prefixes are never negatively cached)", got)
	}
}

// TestAPIKeyRandomKeyFloodIsBounded fires a flood of random keys and checks
// that every one fails closed while the directory never sees more than the
// lookup gate allows at once, so the connection pool cannot be drained.
func TestAPIKeyRandomKeyFloodIsBounded(t *testing.T) {
	dir := &countingDir{delay: 2 * time.Millisecond}
	a, err := newAPIKey(dir, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	const flood = 200
	var wg sync.WaitGroup
	var accepted atomic.Int64
	for i := 0; i < flood; i++ {
		key := randomKey(t)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := a.Authenticate(context.Background(), request(t, key)); err == nil {
				accepted.Add(1)
			}
		}()
	}
	wg.Wait()
	if accepted.Load() != 0 {
		t.Fatalf("%d random keys accepted", accepted.Load())
	}
	if peak := dir.peak.Load(); peak > maxConcurrentKeyLookups {
		t.Fatalf("peak concurrent lookups = %d, want <= %d", peak, maxConcurrentKeyLookups)
	}
}

// TestAPIKeyLookupWaitHonoursCancellation keeps a queued lookup from
// outliving its request.
func TestAPIKeyLookupWaitHonoursCancellation(t *testing.T) {
	a, err := newAPIKey(&countingDir{}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < maxConcurrentKeyLookups; i++ {
		if err := a.gate.acquire(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := a.Authenticate(ctx, request(t, randomKey(t))); err == nil {
		t.Fatal("lookup ran without a free slot")
	}
}

// TestNegativePrefixCacheStaysBounded proves a churn of unique prefixes keeps
// the cache at its cap.
func TestNegativePrefixCacheStaysBounded(t *testing.T) {
	c := newNegativePrefixCache(time.Now)
	c.max = 8
	for i := 0; i < 100; i++ {
		c.add(randomKey(t)[:APIKeyPrefixLen])
		if len(c.entries) > c.max {
			t.Fatalf("cache grew to %d entries, cap %d", len(c.entries), c.max)
		}
	}
}

// authErrOf drops the principal so codeOf can inspect the error.
func authErrOf(_ Principal, err error) error { return err }
