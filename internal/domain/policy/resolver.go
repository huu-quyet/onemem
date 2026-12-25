package policy

import (
	"container/list"
	"context"
	"log/slog"
	"sync"
	"time"
)

// TenantSource reads the policy a tenant was given with `onemem policy apply`.
// found=false means the tenant has no row and runs on the fallback.
type TenantSource interface {
	TenantPolicy(ctx context.Context, tenantID string) (raw []byte, found bool, err error)
}

// ProjectSource reads the project policy bound to (tenant, scope_key). A store
// implements this alongside TenantSource; a source that does not is simply
// treated as having no project layer.
type ProjectSource interface {
	ProjectPolicy(ctx context.Context, tenantID, scopeKey string) (raw []byte, found bool, err error)
}

// Resolved is a validated policy and its canonical version.
type Resolved struct {
	Policy  Policy
	Version string
}

// DefaultResolverTTL bounds how long a policy change takes to reach a running
// server: no restart, no hot-reload signal, at most this long.
const DefaultResolverTTL = 5 * time.Second

// defaultResolverCapacity bounds the resolver cache. A long-lived process sees
// young tenant ids and short-lived project keys, so an unbounded map would grow
// forever; 1024 covers a large deployment's hot set.
const defaultResolverCapacity = 1024

// Resolver picks the policy for a tenant (and optionally a project). A missing
// row, an unreadable table or an invalid row never fails a request: the last
// good value is kept, otherwise the fallback applies, and the problem is logged.
type Resolver struct {
	fallback Resolved
	src      TenantSource
	ttl      time.Duration
	now      func() time.Time

	mu       sync.Mutex
	order    *list.List
	entries  map[string]*list.Element
	capacity int
}

type resolverEntry struct {
	key     string
	val     Resolved
	expires time.Time
}

// NewResolver builds a resolver. A nil src always returns the fallback, which
// is the embedded behavior (policy comes from onemem.json).
func NewResolver(fallback Policy, fallbackVersion string, src TenantSource, ttl time.Duration) *Resolver {
	return &Resolver{
		fallback: Resolved{Policy: fallback, Version: fallbackVersion},
		src:      src,
		ttl:      ttl,
		now:      time.Now,
		order:    list.New(),
		entries:  make(map[string]*list.Element),
		capacity: defaultResolverCapacity,
	}
}

// For returns the policy in force for the tenant.
func (r *Resolver) For(ctx context.Context, tenantID string) Resolved {
	return r.ForScope(ctx, tenantID, "")
}

// ForScope returns the policy in force for a tenant and, when scopeKey is set,
// the project layer narrowed on top of it.
func (r *Resolver) ForScope(ctx context.Context, tenantID, scopeKey string) Resolved {
	if r.src == nil {
		return r.fallback
	}
	key := tenantID
	if scopeKey != "" {
		key = tenantID + "|" + scopeKey
	}
	now := r.now()
	r.mu.Lock()
	var cached resolverEntry
	var hadLastGood bool
	if el, ok := r.entries[key]; ok {
		r.order.MoveToFront(el)
		cached = el.Value.(resolverEntry)
		hadLastGood = true
	}
	r.mu.Unlock()
	if hadLastGood && now.Before(cached.expires) {
		return cached.val
	}

	val, err := r.load(ctx, tenantID, scopeKey)
	if err != nil {
		slog.Warn("tenant policy unavailable", "tenant_id", tenantID, "scope_key", scopeKey,
			"err", err, "serving", servingLabel(hadLastGood))
		val = r.fallback
		if hadLastGood {
			val = cached.val
		}
	}
	r.put(key, resolverEntry{key: key, val: val, expires: now.Add(r.ttl)})
	return val
}

func servingLabel(hadLastGood bool) string {
	if hadLastGood {
		return "last_good"
	}
	return "fallback"
}

// put stores an entry and evicts the least recently used one when the cache is
// full. Expired entries are reclaimed first.
func (r *Resolver) put(key string, entry resolverEntry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if el, ok := r.entries[key]; ok {
		el.Value = entry
		r.order.MoveToFront(el)
		return
	}
	now := r.now()
	for el := r.order.Back(); el != nil && len(r.entries) >= r.capacity; {
		prev := el.Prev()
		evicted := el.Value.(resolverEntry)
		if now.Before(evicted.expires) {
			break
		}
		r.order.Remove(el)
		delete(r.entries, evicted.key)
		el = prev
	}
	for len(r.entries) >= r.capacity {
		el := r.order.Back()
		if el == nil {
			break
		}
		r.order.Remove(el)
		delete(r.entries, el.Value.(resolverEntry).key)
	}
	r.entries[key] = r.order.PushFront(entry)
}

func (r *Resolver) load(ctx context.Context, tenantID, scopeKey string) (Resolved, error) {
	raw, found, err := r.src.TenantPolicy(ctx, tenantID)
	if err != nil {
		return Resolved{}, err
	}
	// A tenant without a row still has project policies: they narrow the fallback.
	p, v := r.fallback.Policy, r.fallback.Version
	if found {
		if p, v, err = Parse(raw); err != nil {
			return Resolved{}, err
		}
	}
	if scopeKey == "" {
		return Resolved{Policy: p, Version: v}, nil
	}
	psrc, ok := r.src.(ProjectSource)
	if !ok {
		return Resolved{Policy: p, Version: v}, nil
	}
	praw, pfound, err := psrc.ProjectPolicy(ctx, tenantID, scopeKey)
	if err != nil {
		return Resolved{}, err
	}
	if !pfound {
		return Resolved{Policy: p, Version: v}, nil
	}
	project, _, err := Parse(praw)
	if err != nil {
		// A broken project policy must not take the tenant policy down with it;
		// fall through to the tenant layer and let the warning travel.
		slog.Warn("project policy invalid", "tenant_id", tenantID, "scope_key", scopeKey, "err", err)
		return Resolved{Policy: p, Version: v}, nil
	}
	narrowed := Narrow(p, project)
	nv, err := Version(narrowed)
	if err != nil {
		return Resolved{}, err
	}
	return Resolved{Policy: narrowed, Version: CombinedVersion(v, nv)}, nil
}
