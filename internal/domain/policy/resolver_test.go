package policy

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

type fakeSource struct {
	raw   []byte
	found bool
	err   error
	calls int
}

func (f *fakeSource) TenantPolicy(context.Context, string) ([]byte, bool, error) {
	f.calls++
	return f.raw, f.found, f.err
}

func encode(t *testing.T, mutate func(*Policy)) []byte {
	t.Helper()
	p := Default()
	mutate(&p)
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestResolverFallsBackWithoutSourceOrRow(t *testing.T) {
	def := Default()
	v, _ := Version(def)

	if got := NewResolver(def, v, nil, time.Second).For(context.Background(), "t1"); got.Version != v {
		t.Fatalf("nil source: version %q, want fallback %q", got.Version, v)
	}
	src := &fakeSource{found: false}
	if got := NewResolver(def, v, src, time.Second).For(context.Background(), "t1"); got.Version != v {
		t.Fatalf("no row: version %q, want fallback %q", got.Version, v)
	}
}

func TestResolverUsesTenantRowAndCachesWithinTTL(t *testing.T) {
	def := Default()
	v, _ := Version(def)
	raw := encode(t, func(p *Policy) { p.Context.RecallBudgetTokens = 2048 })
	src := &fakeSource{raw: raw, found: true}
	r := NewResolver(def, v, src, time.Minute)
	now := time.Now()
	r.now = func() time.Time { return now }

	got := r.For(context.Background(), "t1")
	if got.Policy.Context.RecallBudgetTokens != 2048 || got.Version == v {
		t.Fatalf("tenant row not applied: %+v", got)
	}
	r.For(context.Background(), "t1")
	if src.calls != 1 {
		t.Fatalf("source called %d times inside the TTL, want 1", src.calls)
	}

	// After the TTL a changed row is picked up without a restart.
	src.raw = encode(t, func(p *Policy) { p.Context.RecallBudgetTokens = 3000 })
	now = now.Add(2 * time.Minute)
	if got := r.For(context.Background(), "t1"); got.Policy.Context.RecallBudgetTokens != 3000 {
		t.Fatalf("changed row not picked up: %+v", got.Policy.Context)
	}
}

func TestResolverNeverFailsARequest(t *testing.T) {
	def := Default()
	v, _ := Version(def)
	src := &fakeSource{raw: []byte(`{"schema_version": 1, "unknown_field": true}`), found: true}
	r := NewResolver(def, v, src, 0)

	// Invalid row and no last-good value: fallback.
	if got := r.For(context.Background(), "t1"); got.Version != v {
		t.Fatalf("invalid row: version %q, want fallback", got.Version)
	}

	// A good value, then the table becomes unreadable: keep serving the good one.
	src.raw = encode(t, func(p *Policy) { p.Context.RecallBudgetTokens = 2048 })
	good := r.For(context.Background(), "t1")
	if good.Policy.Context.RecallBudgetTokens != 2048 {
		t.Fatalf("good row not applied: %+v", good)
	}
	src.err = errors.New("connection refused")
	if got := r.For(context.Background(), "t1"); got.Version != good.Version {
		t.Fatalf("outage: version %q, want last good %q", got.Version, good.Version)
	}
}
