package postgres

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/identity"
)

// DelegatedUser resolves the user a service principal acts for, creating it on
// first use. Both live in the tenant of the service's own credential. A service
// may not act as another service.
func (s *Store) DelegatedUser(ctx context.Context, tenantID, serviceID, ref string, create bool) (string, error) {
	var userID string
	err := s.withTenant(ctx, domain.Scope{TenantID: tenantID, UserID: serviceID}, func(tx pgx.Tx) error {
		var isService bool
		err := tx.QueryRow(ctx, `
			SELECT kind = 'service' AND disabled_at IS NULL FROM onemem.users
			 WHERE tenant_id = $1 AND id = $2`, tenantID, serviceID).Scan(&isService)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !isService) {
			return identity.ErrNotService
		}
		if err != nil {
			return err
		}
		find := func() (disabled, service bool, err error) {
			err = tx.QueryRow(ctx, `
				SELECT id::text, disabled_at IS NOT NULL, kind = 'service' FROM onemem.users
				 WHERE tenant_id = $1 AND external_ref = $2`, tenantID, ref).Scan(&userID, &disabled, &service)
			return disabled, service, err
		}
		disabled, service, err := find()
		if errors.Is(err, pgx.ErrNoRows) {
			if !create {
				return identity.ErrUnknownUser
			}
			tag, insertErr := tx.Exec(ctx, `
				INSERT INTO onemem.users (id, tenant_id, external_ref, display_name) VALUES ($1, $2, $3, $3)
				ON CONFLICT (tenant_id, external_ref) WHERE external_ref IS NOT NULL DO NOTHING`,
				uuid.Must(uuid.NewV7()).String(), tenantID, ref)
			if insertErr != nil {
				return insertErr
			}
			disabled, service, err = find()
			if err == nil && tag.RowsAffected() == 1 {
				err = appendAuditTx(ctx, tx, tenantID, "system", serviceID, "user.delegate.create", "user", userID, nil)
			}
		}
		switch {
		case err != nil:
			return err
		case service:
			return identity.ErrNotFound
		case disabled:
			return identity.ErrDisabled
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return userID, nil
}

// EnsureService returns the service principal ref of the tenant, and creates it with
// id when there is none. A person with the same reference is never turned into one.
func (s *Store) EnsureService(ctx context.Context, tenantID, id, ref string) (string, error) {
	err := s.withTenant(ctx, domain.Scope{TenantID: tenantID, UserID: id}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO onemem.users (id, tenant_id, external_ref, display_name, kind) VALUES ($1, $2, $3, $3, 'service')
			ON CONFLICT (tenant_id, external_ref) WHERE external_ref IS NOT NULL DO NOTHING`, id, tenantID, ref); err != nil {
			return err
		}
		var service, disabled bool
		if err := tx.QueryRow(ctx, `
			SELECT id::text, kind = 'service', disabled_at IS NOT NULL FROM onemem.users
			 WHERE tenant_id = $1 AND external_ref = $2`, tenantID, ref).Scan(&id, &service, &disabled); err != nil {
			return err
		}
		if !service {
			return identity.ErrNotService
		}
		if disabled {
			return identity.ErrDisabled
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return id, nil
}
