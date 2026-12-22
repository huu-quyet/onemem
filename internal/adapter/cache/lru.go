package cache

import (
	"container/list"
	"context"
	"sync"
	"time"
)

type lruItem struct {
	key     string
	value   []byte
	expires time.Time
}

type lruCache struct {
	counters
	mu       sync.Mutex
	capacity int
	order    *list.List
	items    map[string]*list.Element
}

// NewLRU returns an in-process LRU with per-entry TTL.
func NewLRU(capacity int) Cache {
	if capacity <= 0 {
		capacity = 4096
	}
	return &lruCache{
		counters: counters{driver: "lru"},
		capacity: capacity,
		order:    list.New(),
		items:    make(map[string]*list.Element, capacity),
	}
}

func (c *lruCache) Get(_ context.Context, key string) ([]byte, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		c.misses.Add(1)
		return nil, false, nil
	}
	it := el.Value.(*lruItem)
	if !it.expires.IsZero() && time.Now().After(it.expires) {
		c.order.Remove(el)
		delete(c.items, key)
		c.misses.Add(1)
		return nil, false, nil
	}
	c.order.MoveToFront(el)
	c.hits.Add(1)
	return it.value, true, nil
}

func (c *lruCache) Put(_ context.Context, key string, value []byte, ttl time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	var expires time.Time
	if ttl > 0 {
		expires = time.Now().Add(jitter(ttl))
	}
	if el, ok := c.items[key]; ok {
		it := el.Value.(*lruItem)
		it.value = value
		it.expires = expires
		c.order.MoveToFront(el)
		c.sets.Add(1)
		return nil
	}
	el := c.order.PushFront(&lruItem{key: key, value: value, expires: expires})
	c.items[key] = el
	for c.order.Len() > c.capacity {
		last := c.order.Back()
		if last == nil {
			break
		}
		it := last.Value.(*lruItem)
		c.order.Remove(last)
		delete(c.items, it.key)
	}
	c.sets.Add(1)
	return nil
}

func (c *lruCache) Delete(_ context.Context, key string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		c.order.Remove(el)
		delete(c.items, key)
		c.deletes.Add(1)
	}
	return nil
}

func (c *lruCache) DeletePrefix(_ context.Context, prefix string) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for key, el := range c.items {
		if len(key) >= len(prefix) && key[:len(prefix)] == prefix {
			c.order.Remove(el)
			delete(c.items, key)
			n++
		}
	}
	c.deletes.Add(int64(n))
	return n, nil
}

func (c *lruCache) Close() error { return nil }
