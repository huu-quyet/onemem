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

// CacheVersions returns what a cached recall depends on. The journal position is
// the sum over the user's sessions, whose sequences only grow; reading it here
// spares every turn an update of the user's row.
func (s *Store) CacheVersions(ctx context.Context, scope domain.Scope) (domain.CacheVersions, error) {
	var v domain.CacheVersions
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT u.epoch_cold, u.epoch_hot,
			       (SELECT coalesce(sum(s.last_seq + 1), 0)::bigint FROM onemem.sessions s
			         WHERE s.tenant_id = u.tenant_id AND s.user_id = u.id)
			  FROM onemem.users u WHERE u.tenant_id = $1 AND u.id = $2`,
			scope.TenantID, scope.UserID).Scan(&v.Cold, &v.Hot, &v.Journal)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return v, domain.ErrNotFound
	}
	return v, err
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

// ActiveProfile returns the active profile for the agent in scope, else the one
// the user has for every agent. Another agent's profile is never returned.
func (s *Store) ActiveProfile(ctx context.Context, scope domain.Scope) (domain.Profile, bool, error) {
	var p domain.Profile
	var found bool
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			SELECT id::text, version, content, rendered, token_count, source_event_ids::text[], created_at
			FROM onemem.profiles
			WHERE tenant_id = $1 AND user_id = $2 AND agent_id IN ($3, '') AND is_active
			ORDER BY agent_id = '', version DESC LIMIT 1`,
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
