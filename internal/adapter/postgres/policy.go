package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
)

// TenantPolicy returns the stored policy JSON for a tenant, if one was applied.
// It runs under the app role, so RLS limits the read to that tenant.
func (s *Store) TenantPolicy(ctx context.Context, tenantID string) ([]byte, bool, error) {
	var raw string
	found := false
	err := s.withTenant(ctx, domain.Scope{TenantID: tenantID}, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx,
			`SELECT policy::text FROM onemem.tenant_policies WHERE tenant_id = $1`, tenantID).Scan(&raw)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		return nil
	})
	return []byte(raw), found, err
}

// TenantPolicyRow is one stored policy as `onemem policy show` prints it.
type TenantPolicyRow struct {
	Version   string
	Policy    []byte
	UpdatedAt time.Time
	UpdatedBy string
}

// ProjectPolicy returns the stored project policy for (tenant, scope_key).
// found=false means the project runs on the tenant layer alone.
func (s *Store) ProjectPolicy(ctx context.Context, tenantID, scopeKey string) ([]byte, bool, error) {
	var raw string
	found := false
	err := s.withTenant(ctx, domain.Scope{TenantID: tenantID}, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx,
			`SELECT policy::text FROM onemem.project_policies
			  WHERE tenant_id = $1 AND scope_key = $2`, tenantID, scopeKey).Scan(&raw)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		return nil
	})
	return []byte(raw), found, err
}

// ApplyProjectPolicy stores a validated project policy. It is idempotent by
// version, like ApplyTenantPolicy.
func (a *Admin) ApplyProjectPolicy(ctx context.Context, tenantSlug, scopeKey string, policyJSON []byte, version, by string) (bool, error) {
	if !domain.ValidateScopeKey(scopeKey) || scopeKey == "" {
		return false, fmt.Errorf("invalid scope key")
	}
	tx, err := a.conn.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)

	var tenantID string
	if err := tx.QueryRow(ctx, `SELECT id::text FROM onemem.tenants WHERE slug = $1`, tenantSlug).Scan(&tenantID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, fmt.Errorf("tenant %q not found", tenantSlug)
		}
		return false, err
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('onemem.tenant_id', $1, true)`, tenantID); err != nil {
		return false, fmt.Errorf("set tenant context: %w", err)
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO onemem.project_policies (tenant_id, scope_key, policy, policy_version, updated_by)
		VALUES ($1, $2, $3::text::jsonb, $4, $5)
		ON CONFLICT (tenant_id, scope_key) DO UPDATE
		   SET policy = EXCLUDED.policy, policy_version = EXCLUDED.policy_version, updated_by = EXCLUDED.updated_by
		 WHERE onemem.project_policies.policy_version IS DISTINCT FROM EXCLUDED.policy_version`,
		tenantID, scopeKey, string(policyJSON), version, by)
	if err != nil {
		return false, fmt.Errorf("store project policy: %w", err)
	}
	changed := tag.RowsAffected() > 0
	if changed {
		if err := appendAuditTx(ctx, tx, tenantID, "system", by, "policy.apply", "project_policy", scopeKey,
			map[string]any{"policy_version": version, "scope_key": scopeKey}); err != nil {
			return false, fmt.Errorf("audit policy apply: %w", err)
		}
	}
	return changed, tx.Commit(ctx)
}

// ShowProjectPolicy reads the stored project policy for (tenant slug, scope_key).
func (a *Admin) ShowProjectPolicy(ctx context.Context, tenantSlug, scopeKey string) (TenantPolicyRow, bool, error) {
	tx, err := a.conn.Begin(ctx)
	if err != nil {
		return TenantPolicyRow{}, false, err
	}
	defer tx.Rollback(ctx)

	var tenantID string
	if err := tx.QueryRow(ctx, `SELECT id::text FROM onemem.tenants WHERE slug = $1`, tenantSlug).Scan(&tenantID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return TenantPolicyRow{}, false, fmt.Errorf("tenant %q not found", tenantSlug)
		}
		return TenantPolicyRow{}, false, err
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('onemem.tenant_id', $1, true)`, tenantID); err != nil {
		return TenantPolicyRow{}, false, fmt.Errorf("set tenant context: %w", err)
	}
	var row TenantPolicyRow
	var raw string
	err = tx.QueryRow(ctx, `
		SELECT policy::text, policy_version, updated_at, updated_by
		  FROM onemem.project_policies WHERE tenant_id = $1 AND scope_key = $2`, tenantID, scopeKey).
		Scan(&raw, &row.Version, &row.UpdatedAt, &row.UpdatedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return TenantPolicyRow{}, false, nil
	}
	if err != nil {
		return TenantPolicyRow{}, false, err
	}
	row.Policy = []byte(raw)
	return row, true, nil
}

// ApplyTenantPolicy stores a validated policy for the tenant. It is idempotent
// by version: the same hash changes nothing and writes no audit row.
func (a *Admin) ApplyTenantPolicy(ctx context.Context, tenantSlug string, policyJSON []byte, version, by string) (bool, error) {
	tx, err := a.conn.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)

	var tenantID string
	if err := tx.QueryRow(ctx, `SELECT id::text FROM onemem.tenants WHERE slug = $1`, tenantSlug).Scan(&tenantID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, fmt.Errorf("tenant %q not found", tenantSlug)
		}
		return false, err
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('onemem.tenant_id', $1, true)`, tenantID); err != nil {
		return false, fmt.Errorf("set tenant context: %w", err)
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO onemem.tenant_policies (tenant_id, policy, policy_version, updated_by)
		VALUES ($1, $2::text::jsonb, $3, $4)
		ON CONFLICT (tenant_id) DO UPDATE
		   SET policy = EXCLUDED.policy, policy_version = EXCLUDED.policy_version, updated_by = EXCLUDED.updated_by
		 WHERE onemem.tenant_policies.policy_version IS DISTINCT FROM EXCLUDED.policy_version`,
		tenantID, string(policyJSON), version, by)
	if err != nil {
		return false, fmt.Errorf("store policy: %w", err)
	}
	changed := tag.RowsAffected() > 0
	if changed {
		if err := appendAuditTx(ctx, tx, tenantID, "system", by, "policy.apply", "tenant_policy", version,
			map[string]any{"policy_version": version}); err != nil {
			return false, fmt.Errorf("audit policy apply: %w", err)
		}
	}
	return changed, tx.Commit(ctx)
}

// ShowTenantPolicy reads the stored policy for a tenant slug.
func (a *Admin) ShowTenantPolicy(ctx context.Context, tenantSlug string) (TenantPolicyRow, bool, error) {
	tx, err := a.conn.Begin(ctx)
	if err != nil {
		return TenantPolicyRow{}, false, err
	}
	defer tx.Rollback(ctx)

	var tenantID string
	if err := tx.QueryRow(ctx, `SELECT id::text FROM onemem.tenants WHERE slug = $1`, tenantSlug).Scan(&tenantID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return TenantPolicyRow{}, false, fmt.Errorf("tenant %q not found", tenantSlug)
		}
		return TenantPolicyRow{}, false, err
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('onemem.tenant_id', $1, true)`, tenantID); err != nil {
		return TenantPolicyRow{}, false, fmt.Errorf("set tenant context: %w", err)
	}
	var row TenantPolicyRow
	var raw string
	err = tx.QueryRow(ctx, `
		SELECT policy::text, policy_version, updated_at, updated_by
		  FROM onemem.tenant_policies WHERE tenant_id = $1`, tenantID).
		Scan(&raw, &row.Version, &row.UpdatedAt, &row.UpdatedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return TenantPolicyRow{}, false, nil
	}
	if err != nil {
		return TenantPolicyRow{}, false, err
	}
	row.Policy = []byte(raw)
	return row, true, nil
}
