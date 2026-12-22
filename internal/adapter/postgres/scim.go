package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
)

func scimScope(tenantID string) domain.Scope {
	return domain.Scope{TenantID: tenantID}
}

const scimUserColumns = `id::text, coalesce(external_ref, ''), coalesce(display_name, ''),
	disabled_at IS NULL, created_at, updated_at, disabled_at`

func scanScimUser(row pgx.Row) (domain.ScimUser, error) {
	var u domain.ScimUser
	err := row.Scan(&u.ID, &u.ExternalID, &u.UserName, &u.Active, &u.CreatedAt, &u.UpdatedAt, &u.DisabledAt)
	return u, err
}

// ListScimUsers returns the tenant's human users, oldest first.
func (s *Store) ListScimUsers(ctx context.Context, tenantID string) ([]domain.ScimUser, error) {
	var out []domain.ScimUser
	err := s.withTenant(ctx, scimScope(tenantID), func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT `+scimUserColumns+`
			  FROM onemem.users
			 WHERE tenant_id = $1 AND kind = 'user'
			 ORDER BY created_at, id`, tenantID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			u, err := scanScimUser(rows)
			if err != nil {
				return err
			}
			out = append(out, u)
		}
		return rows.Err()
	})
	return out, err
}

// ScimUserByID returns one human user in the tenant.
func (s *Store) ScimUserByID(ctx context.Context, tenantID, id string) (domain.ScimUser, error) {
	var u domain.ScimUser
	err := s.withTenant(ctx, scimScope(tenantID), func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
			SELECT `+scimUserColumns+`
			  FROM onemem.users
			 WHERE tenant_id = $1 AND id = $2 AND kind = 'user'`, tenantID, id)
		var err error
		u, err = scanScimUser(row)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrScimNotFound
		}
		return err
	})
	return u, err
}

// CreateScimUser inserts a human user and, when issuer is set, the link that
// lets a federated token resolve to it. externalId is the IdP's immutable id and
// becomes the user's external_ref.
func (s *Store) CreateScimUser(ctx context.Context, tenantID, externalID, userName, issuer string) (domain.ScimUser, error) {
	var u domain.ScimUser
	id := uuid.Must(uuid.NewV7()).String()
	err := s.withTenant(ctx, scimScope(tenantID), func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
			INSERT INTO onemem.users (id, tenant_id, external_ref, display_name, kind)
			VALUES ($1,$2,$3,$4,'user')
			RETURNING `+scimUserColumns, id, tenantID, externalID, userName)
		var err error
		u, err = scanScimUser(row)
		if err != nil {
			return err
		}
		if issuer != "" {
			if _, err := tx.Exec(ctx, `SELECT onemem.link_scim_user($1,$2,$3,$4)`,
				tenantID, issuer, externalID, id); err != nil {
				return fmt.Errorf("link scim user: %w", err)
			}
		}
		return appendAuditTx(ctx, tx, tenantID, "system", "scim", "user.scim.create", "user", id,
			map[string]any{"issuer": issuer})
	})
	return u, err
}

// UpdateScimUser replaces the mutable attributes. externalId is immutable and
// is not accepted here.
func (s *Store) UpdateScimUser(ctx context.Context, tenantID, id, userName string, active bool) (domain.ScimUser, error) {
	var u domain.ScimUser
	err := s.withTenant(ctx, scimScope(tenantID), func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
			UPDATE onemem.users
			   SET display_name = $3,
			       disabled_at = CASE WHEN $4 THEN NULL ELSE coalesce(disabled_at, now()) END
			 WHERE tenant_id = $1 AND id = $2 AND kind = 'user'
			 RETURNING `+scimUserColumns, tenantID, id, userName, active)
		var err error
		u, err = scanScimUser(row)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrScimNotFound
		}
		if err != nil {
			return err
		}
		action := "user.scim.update"
		if !active {
			action = "user.scim.deactivate"
		}
		return appendAuditTx(ctx, tx, tenantID, "system", "scim", action, "user", id, nil)
	})
	return u, err
}

// DisableScimUser soft deletes a user: the row and its audit history stay, but
// every authentication path fails closed.
func (s *Store) DisableScimUser(ctx context.Context, tenantID, id string) error {
	return s.withTenant(ctx, scimScope(tenantID), func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE onemem.users SET disabled_at = coalesce(disabled_at, now())
			 WHERE tenant_id = $1 AND id = $2 AND kind = 'user'`, tenantID, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return domain.ErrScimNotFound
		}
		return appendAuditTx(ctx, tx, tenantID, "system", "scim", "user.scim.delete", "user", id, nil)
	})
}
