package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
)

func bumpEpoch(ctx context.Context, tx pgx.Tx, scope domain.Scope, column string, n int64) error {
	if column != "epoch_cold" && column != "epoch_hot" {
		return fmt.Errorf("store: unknown epoch column %q", column)
	}
	tag, err := tx.Exec(ctx,
		"UPDATE onemem.users SET "+column+" = "+column+" + $3 WHERE tenant_id = $1 AND id = $2",
		scope.TenantID, scope.UserID, n)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return nil
}

// Epochs returns the user's cold/hot epoch pair.
func (s *Store) Epochs(ctx context.Context, scope domain.Scope) (int64, int64, error) {
	var cold, hot int64
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx,
			`SELECT epoch_cold, epoch_hot FROM onemem.users WHERE tenant_id = $1 AND id = $2`,
			scope.TenantID, scope.UserID).Scan(&cold, &hot)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, domain.ErrNotFound
	}
	return cold, hot, err
}

// BumpHot increments the fact/session epoch.
func (s *Store) BumpHot(ctx context.Context, scope domain.Scope, n int64) error {
	if n < 0 {
		return fmt.Errorf("store: negative epoch bump")
	}
	return s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		return bumpEpoch(ctx, tx, scope, "epoch_hot", n)
	})
}

// BumpCold increments the profile/skill/procedure epoch.
func (s *Store) BumpCold(ctx context.Context, scope domain.Scope, n int64) error {
	if n < 0 {
		return fmt.Errorf("store: negative epoch bump")
	}
	return s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		return bumpEpoch(ctx, tx, scope, "epoch_cold", n)
	})
}

// ActiveProfile returns the active profile document, if any.
func (s *Store) ActiveProfile(ctx context.Context, scope domain.Scope) (domain.Profile, bool, error) {
	var p domain.Profile
	var found bool
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			SELECT id::text, version, content, rendered, token_count, source_event_ids::text[], created_at
			FROM onemem.profiles
			WHERE tenant_id = $1 AND user_id = $2 AND agent_id = $3 AND is_active
			ORDER BY version DESC LIMIT 1`,
			scope.TenantID, scope.UserID, scope.AgentID).Scan(&p.ID, &p.Version, &p.Content, &p.Rendered, &p.TokenCount, &p.SourceEventIDs, &p.UpdatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		return nil
	})
	return p, found, err
}
