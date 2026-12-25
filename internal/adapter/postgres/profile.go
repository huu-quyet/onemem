package postgres

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
)

// PutProfile writes a new immutable profile version and activates it in one
// transaction. The active pointer, the version row and the cold epoch move
// together, so a crash can never leave two active versions or a stale render.
func (s *Store) PutProfile(ctx context.Context, scope domain.Scope, in domain.ProfileInput) (domain.Profile, error) {
	if len(in.Content) == 0 || !json.Valid(in.Content) {
		return domain.Profile{}, fmt.Errorf("store: profile content must be valid JSON")
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(in.Content, &obj); err != nil {
		return domain.Profile{}, fmt.Errorf("store: profile content must be a JSON object")
	}
	if in.Rendered == "" {
		return domain.Profile{}, fmt.Errorf("store: profile rendered text is required")
	}
	rendered := in.Rendered
	tokens := in.TokenCount
	if tokens == 0 {
		tokens = len(rendered)/4 + 1
	}
	if len(in.SourceEventIDs) > 128 {
		return domain.Profile{}, fmt.Errorf("store: too many profile source events")
	}

	var out domain.Profile
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		// The caller read the turns earlier; one forgotten since must not come
		// back through the profile.
		src, err := lockEvidence(ctx, tx, scope, in.SourceEventIDs)
		if err != nil {
			return err
		}
		if src.redacted {
			return domain.ErrForgottenSource
		}
		if _, err := lockUser(ctx, tx, scope); err != nil {
			return err
		}
		var version int
		if err := tx.QueryRow(ctx, `
			SELECT COALESCE(MAX(version), 0) + 1
			FROM onemem.profiles
			WHERE tenant_id = $1 AND user_id = $2 AND agent_id = $3`,
			scope.TenantID, scope.UserID, scope.AgentID).Scan(&version); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE onemem.profiles SET is_active = false
			WHERE tenant_id = $1 AND user_id = $2 AND agent_id = $3 AND is_active`,
			scope.TenantID, scope.UserID, scope.AgentID); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
			INSERT INTO onemem.profiles
			  (id, tenant_id, user_id, agent_id, version, content, rendered,
			   token_count, source_event_ids, is_active)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, coalesce($9::text[], '{}')::uuid[], true)
			RETURNING id::text, version, content, rendered, token_count,
			          source_event_ids::text[], created_at`,
			event.NewUUIDv7(), scope.TenantID, scope.UserID, scope.AgentID, version,
			in.Content, rendered, tokens, in.SourceEventIDs).
			Scan(&out.ID, &out.Version, &out.Content, &out.Rendered, &out.TokenCount,
				&out.SourceEventIDs, &out.UpdatedAt); err != nil {
			return err
		}
		return bumpEpoch(ctx, tx, scope, "epoch_cold", 1)
	})
	if err != nil {
		return domain.Profile{}, err
	}
	return out, nil
}
