package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
)

// defaultDecayBatch bounds one DecayFacts call when the caller passes no limit.
const defaultDecayBatch = 500

// DecayFacts lowers the confidence of the user's live facts under d. A fact is
// touched at most once per d.MinStep; extra.decayed_at records the last step so
// the next one decays only the time since. Redacted facts are left alone.
func (s *Store) DecayFacts(ctx context.Context, scope domain.Scope, d domain.FactDecay, limit int) (int, error) {
	if scope.TenantID == "" || scope.UserID == "" {
		return 0, errors.New("store: empty tenant scope")
	}
	if d.HalfLife <= 0 {
		return 0, nil
	}
	if limit <= 0 {
		limit = defaultDecayBatch
	}
	if d.MinStep <= 0 {
		d.MinStep = 24 * time.Hour
	}
	now := d.Now
	if now.IsZero() {
		now = time.Now()
	}
	now = now.UTC()

	type due struct {
		id    string
		conf  float64
		since time.Time
	}
	changed := 0
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		if _, err := lockUser(ctx, tx, scope); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
			SELECT id::text, confidence,
			       coalesce((extra->>'decayed_at')::timestamptz, created_at) AS since
			  FROM onemem.memory_facts
			 WHERE tenant_id = $1 AND user_id = $2
			   AND valid_to IS NULL AND tx_to IS NULL
			   AND statement IS DISTINCT FROM '[REDACTED]'
			   AND confidence > $3
			   AND coalesce((extra->>'decayed_at')::timestamptz, created_at) <= $4
			 ORDER BY since, id
			 LIMIT $5`,
			scope.TenantID, scope.UserID, d.Floor, now.Add(-d.MinStep), limit)
		if err != nil {
			return fmt.Errorf("select decaying facts: %w", err)
		}
		var batch []due
		for rows.Next() {
			var it due
			if err := rows.Scan(&it.id, &it.conf, &it.since); err != nil {
				rows.Close()
				return err
			}
			batch = append(batch, it)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}

		for _, it := range batch {
			next := d.Apply(it.conf, now.Sub(it.since))
			if next >= it.conf {
				continue
			}
			tag, err := tx.Exec(ctx, `
				UPDATE onemem.memory_facts
				   SET confidence = $4,
				       extra = coalesce(extra, '{}'::jsonb) ||
				               jsonb_build_object('decayed_at', $5::timestamptz)
				 WHERE tenant_id = $1 AND user_id = $2 AND id = $3::uuid
				   AND valid_to IS NULL AND tx_to IS NULL`,
				scope.TenantID, scope.UserID, it.id, next, now)
			if err != nil {
				return fmt.Errorf("decay fact: %w", err)
			}
			changed += int(tag.RowsAffected())
		}
		if changed == 0 {
			return nil
		}
		// Recall ranks by confidence, so cached hot answers are stale now.
		return bumpEpoch(ctx, tx, scope, "epoch_hot", 1)
	})
	if err != nil {
		return 0, err
	}
	return changed, nil
}
