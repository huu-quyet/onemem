package postgres

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/identity"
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

// ListScimUsers returns one page of the tenant's human users, oldest first, and
// how many match in total.
func (s *Store) ListScimUsers(ctx context.Context, tenantID string, q domain.ScimQuery) ([]domain.ScimUser, int, error) {
	const match = `
			  FROM onemem.users
			 WHERE tenant_id = $1 AND kind = 'user'
			   AND ($2 = '' OR external_ref = $2 OR external_ref = $3)
			   AND ($4 = '' OR lower(display_name) = lower($4))`
	var out []domain.ScimUser
	total := 0
	err := s.withTenant(ctx, scimScope(tenantID), func(tx pgx.Tx) error {
		args := []any{tenantID, q.ExternalID, identity.JITRef(q.Issuer, q.ExternalID), q.UserName}
		if err := tx.QueryRow(ctx, "SELECT count(*)"+match, args...).Scan(&total); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, "SELECT "+scimUserColumns+match+`
			 ORDER BY created_at, id OFFSET $5 LIMIT $6`, append(args, max(q.StartIndex-1, 0), max(q.Count, 0))...)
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
	return out, total, err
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

// CreateScimUser makes a person manageable by the identity provider. externalID
// is the provider's immutable id and becomes the user's external_ref.
//
// Someone who logged in before SCIM knew them already has a user, made by JIT
// provisioning for the same issuer and id. That user is returned: a second one
// would leave the login on a row SCIM cannot disable. It keeps its external_ref,
// because services address users by it, and stays disabled if it was. Any other
// user holding the external id is a conflict.
func (s *Store) CreateScimUser(ctx context.Context, tenantID, issuer, externalID, userName string, active bool) (domain.ScimUser, error) {
	var u domain.ScimUser
	err := s.withTenant(ctx, scimScope(tenantID), func(tx pgx.Tx) error {
		var linked *string
		if err := tx.QueryRow(ctx, "SELECT onemem.scim_linked_user($1,$2,$3)::text",
			tenantID, issuer, externalID).Scan(&linked); err != nil {
			return err
		}
		if linked != nil {
			row := tx.QueryRow(ctx, `
				UPDATE onemem.users
				   SET display_name = $4,
				       disabled_at = CASE WHEN $5 THEN disabled_at ELSE coalesce(disabled_at, now()) END
				 WHERE tenant_id = $1 AND id = $2 AND kind = 'user' AND external_ref = $3
				RETURNING `+scimUserColumns, tenantID, *linked, identity.JITRef(issuer, externalID), userName, active)
			var err error
			if u, err = scanScimUser(row); errors.Is(err, pgx.ErrNoRows) {
				return domain.ErrScimConflict
			} else if err != nil {
				return err
			}
			return appendAuditTx(ctx, tx, tenantID, "system", "scim", "user.scim.adopt", "user", u.ID,
				map[string]any{"issuer": issuer})
		}

		id := uuid.Must(uuid.NewV7()).String()
		row := tx.QueryRow(ctx, `
			INSERT INTO onemem.users (id, tenant_id, external_ref, display_name, kind, disabled_at)
			VALUES ($1,$2,$3,$4,'user', CASE WHEN $5 THEN NULL ELSE now() END)
			RETURNING `+scimUserColumns, id, tenantID, externalID, userName, active)
		var err error
		if u, err = scanScimUser(row); err != nil {
			return scimConflict(err)
		}
		if _, err := tx.Exec(ctx, "SELECT onemem.link_scim_user($1,$2,$3,$4)", tenantID, issuer, externalID, id); err != nil {
			return scimConflict(err)
		}
		return appendAuditTx(ctx, tx, tenantID, "system", "scim", "user.scim.create", "user", id,
			map[string]any{"issuer": issuer})
	})
	return u, err
}

func scimConflict(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return domain.ErrScimConflict
	}
	return err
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
