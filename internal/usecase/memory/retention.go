package memory

import (
	"context"
	"log/slog"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
)

// RetentionStore is the slice of the store the purge loop needs.
type RetentionStore interface {
	DueForPurge(ctx context.Context, olderThan time.Duration, limit int) ([]string, error)
	PurgeShortRetention(ctx context.Context, tenantID string, batch int, olderThan time.Duration) (domain.PurgeResult, error)
}

// RetentionConfig drives the short-retention purge loop.
type RetentionConfig struct {
	Store     RetentionStore
	OlderThan time.Duration
	Batch     int
	Log       *slog.Logger
}

// PurgeOnce redacts one batch for every tenant that holds short-retention rows
// older than the window. It returns the number of facts and events redacted.
func PurgeOnce(ctx context.Context, cfg RetentionConfig) (domain.PurgeResult, error) {
	var total domain.PurgeResult
	tenants, err := cfg.Store.DueForPurge(ctx, cfg.OlderThan, 0)
	if err != nil {
		return total, err
	}
	for _, tenantID := range tenants {
		res, err := cfg.Store.PurgeShortRetention(ctx, tenantID, cfg.Batch, cfg.OlderThan)
		if err != nil {
			return total, err
		}
		total.Facts += res.Facts
		total.Events += res.Events
		total.Episodes += res.Episodes
		total.Decisions += res.Decisions
		total.Lessons += res.Lessons
		total.Habits += res.Habits
		if res.Facts+res.Events+res.Episodes+res.Decisions+res.Lessons+res.Habits > 0 {
			cfg.Log.Info("retention purge", "tenant_id", tenantID,
				"facts", res.Facts, "events", res.Events, "episodes", res.Episodes,
				"decisions", res.Decisions, "lessons", res.Lessons, "habits", res.Habits)
		}
	}
	return total, nil
}

// RunPurge calls PurgeOnce on every tick until the context is cancelled. A zero
// interval disables the loop.
func RunPurge(ctx context.Context, interval time.Duration, cfg RetentionConfig) error {
	if interval <= 0 {
		return nil
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if _, err := PurgeOnce(ctx, cfg); err != nil {
				cfg.Log.Warn("retention purge failed", "err", err)
			}
		}
	}
}
