package cache

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/huu-quyet/onemem/internal/usecase/assemble"
)

// ColdRenderer caches blocks [2]-[4] (skills, procedures, profile). Facts and
// history are never cached here.
type ColdRenderer struct {
	cache Cache
	ttl   time.Duration
	sf    singleflight.Group
}

// NewColdRenderer builds a renderer with the default TTL (10 minutes, not
// configurable yet).
func NewColdRenderer(c Cache) *ColdRenderer {
	return &ColdRenderer{cache: c, ttl: 10 * time.Minute}
}

// Render returns the cached cold blocks or renders them once. The bool reports
// whether the result came from cache.
func (r *ColdRenderer) Render(ctx context.Context, key string, render func(context.Context) ([]assemble.Block, error)) ([]assemble.Block, bool, error) {
	if raw, ok, err := r.cache.Get(ctx, key); err == nil && ok {
		var blocks []assemble.Block
		if err := json.Unmarshal(raw, &blocks); err == nil {
			return blocks, true, nil
		}
		// A corrupt entry is treated as a miss and overwritten below.
	}

	v, err, _ := r.sf.Do(key, func() (any, error) {
		blocks, err := render(ctx)
		if err != nil {
			return nil, err
		}
		raw, err := json.Marshal(blocks)
		if err != nil {
			return nil, err
		}
		if err := r.cache.Put(ctx, key, raw, r.ttl); err != nil {
			return nil, err
		}
		return blocks, nil
	})
	if err != nil {
		return nil, false, err
	}
	blocks, ok := v.([]assemble.Block)
	if !ok {
		return nil, false, fmt.Errorf("cold render: unexpected value %T", v)
	}
	return blocks, false, nil
}
