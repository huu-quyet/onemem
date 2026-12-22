package cache

import (
	"context"
	"errors"
	"fmt"
	"time"
)

type chain struct {
	layers []Cache
}

// NewChain composes caches; the first layer is the write target, reads walk
// the layers in order.
func NewChain(layers ...Cache) Cache {
	return &chain{layers: layers}
}

func (c *chain) Get(ctx context.Context, key string) ([]byte, bool, error) {
	for _, layer := range c.layers {
		v, ok, err := layer.Get(ctx, key)
		if err != nil {
			continue
		}
		if ok {
			return v, true, nil
		}
	}
	return nil, false, nil
}

func (c *chain) Put(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	var firstErr error
	for _, layer := range c.layers {
		if err := layer.Put(ctx, key, value, ttl); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (c *chain) Delete(ctx context.Context, key string) error {
	var firstErr error
	for _, layer := range c.layers {
		if err := layer.Delete(ctx, key); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (c *chain) DeletePrefix(ctx context.Context, prefix string) (int, error) {
	total := 0
	var firstErr error
	for _, layer := range c.layers {
		n, err := layer.DeletePrefix(ctx, prefix)
		total += n
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return total, firstErr
}

func (c *chain) Stats() Stats {
	if len(c.layers) == 0 {
		return Stats{Driver: "none"}
	}
	s := c.layers[0].Stats()
	names := ""
	for i, layer := range c.layers {
		if i > 0 {
			names += "+"
		}
		names += layer.Stats().Driver
	}
	s.Driver = names
	return s
}

func (c *chain) Close() error {
	var firstErr error
	for _, layer := range c.layers {
		if err := layer.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// New builds the configured driver chain. Redis is deliberately rejected in
// P0: the adapter lands later, and a silent fallback would hide a config error.
func New(driver, dir string) (Cache, error) {
	switch driver {
	case "", "none":
		return NewNop(), nil
	case "lru":
		return NewLRU(0), nil
	case "bbolt":
		if dir == "" {
			return nil, errors.New("ONEMEM_CACHE_DIR is required for the bbolt cache")
		}
		b, err := NewBbolt(dir)
		if err != nil {
			return nil, err
		}
		return NewChain(b, NewLRU(0)), nil
	case "auto":
		if dir != "" {
			b, err := NewBbolt(dir)
			if err != nil {
				return nil, err
			}
			return NewChain(b, NewLRU(0)), nil
		}
		return NewLRU(0), nil
	case "redis":
		return nil, fmt.Errorf("redis driver is not supported in P0 (use bbolt, lru or none)")
	default:
		return nil, fmt.Errorf("unknown cache driver %q", driver)
	}
}
