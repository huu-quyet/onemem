package postgres

import (
	"context"
	"fmt"
)

// ExtractBacklog returns the number of pending extraction candidates plus queued
// or running consolidation jobs across all tenants, through a function that
// exposes the count and nothing else.
func (s *Store) ExtractBacklog(ctx context.Context) (int64, error) {
	var n int64
	if err := s.pool.QueryRow(ctx, `SELECT onemem.extract_backlog_count()`).Scan(&n); err != nil {
		return 0, fmt.Errorf("extract backlog: %w", err)
	}
	return n, nil
}
