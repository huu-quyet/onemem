package cache

import (
	"context"
	"time"
)

// Namespace prefixes every key with the identity of the database behind the
// cache. A disk or shared cache outlives a database, and tenant ids are not
// unique across databases: embedded mode always uses the same one.
func Namespace(c Cache, id string) Cache {
	return &namespaced{Cache: c, prefix: "db:" + id + ":"}
}

type namespaced struct {
	Cache
	prefix string
}

func (n *namespaced) Get(ctx context.Context, key string) ([]byte, bool, error) {
	return n.Cache.Get(ctx, n.prefix+key)
}

func (n *namespaced) Put(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	return n.Cache.Put(ctx, n.prefix+key, value, ttl)
}

func (n *namespaced) Delete(ctx context.Context, key string) error {
	return n.Cache.Delete(ctx, n.prefix+key)
}

func (n *namespaced) DeletePrefix(ctx context.Context, prefix string) (int, error) {
	return n.Cache.DeletePrefix(ctx, n.prefix+prefix)
}
