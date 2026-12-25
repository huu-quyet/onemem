package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
)

// GroupRow is one group of a tenant and the users stored as its members.
type GroupRow struct {
	Ref        string    `json:"ref"`
	Name       string    `json:"name"`
	Members    []string  `json:"members"`
	Skills     int       `json:"skills"`
	Procedures int       `json:"procedures"`
	CreatedAt  time.Time `json:"created_at"`
}

// CreateGroup adds a group, or renames the one a credential already brought in.
func (a *Admin) CreateGroup(ctx context.Context, tenantSlug, ref, name string) error {
	if !domain.ValidExternalRef(ref) {
		return fmt.Errorf("group ref %q must be 1 to 200 printable ASCII characters without spaces", ref)
	}
	if name == "" {
		name = ref
	}
	return a.changeGroups(ctx, tenantSlug, func(tx pgx.Tx, tenantID string) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO onemem.groups (tenant_id, ref, name) VALUES ($1, $2, $3)
			ON CONFLICT (tenant_id, ref) DO UPDATE SET name = EXCLUDED.name`, tenantID, ref, name); err != nil {
			return fmt.Errorf("create group: %w", err)
		}
		return appendAuditTx(ctx, tx, tenantID, "system", "cli", "group.create", "group", ref, map[string]any{"name": name})
	})
}

// DeleteGroup removes a group with its memberships and every skill and procedure
// it owns. It returns what it held.
func (a *Admin) DeleteGroup(ctx context.Context, tenantSlug, ref string) (GroupRow, error) {
	var gone GroupRow
	err := a.changeGroups(ctx, tenantSlug, func(tx pgx.Tx, tenantID string) error {
		// The lock keeps a write from adding a row to the group after the count.
		if err := lockGroup(ctx, tx, tenantID, ref); err != nil {
			return err
		}
		rows, err := listGroups(ctx, tx, tenantID, ref)
		if err != nil {
			return err
		}
		gone = rows[0]
		if _, err := tx.Exec(ctx, `
			UPDATE onemem.users u SET epoch_cold = epoch_cold + 1
			  FROM onemem.group_members m
			 WHERE m.tenant_id = $1 AND m.group_ref = $2 AND u.tenant_id = m.tenant_id AND u.id = m.user_id`,
			tenantID, ref); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM onemem.groups WHERE tenant_id = $1 AND ref = $2", tenantID, ref); err != nil {
			return fmt.Errorf("delete group: %w", err)
		}
		return appendAuditTx(ctx, tx, tenantID, "system", "cli", "group.delete", "group", ref, map[string]any{
			"members": len(gone.Members), "skills": gone.Skills, "procedures": gone.Procedures,
		})
	})
	return gone, err
}

// AddGroupMember makes a user a member of an existing group.
func (a *Admin) AddGroupMember(ctx context.Context, tenantSlug, ref, userRef string) error {
	return a.changeMember(ctx, tenantSlug, ref, userRef, "group.member.add", `
		INSERT INTO onemem.group_members (tenant_id, group_ref, user_id) VALUES ($1, $2, $3)
		ON CONFLICT DO NOTHING`)
}

// RemoveGroupMember ends a stored membership. A credential that still asserts the
// group keeps giving access.
func (a *Admin) RemoveGroupMember(ctx context.Context, tenantSlug, ref, userRef string) error {
	return a.changeMember(ctx, tenantSlug, ref, userRef, "group.member.remove", `
		DELETE FROM onemem.group_members WHERE tenant_id = $1 AND group_ref = $2 AND user_id = $3`)
}

// ListGroups returns the groups of a tenant by ref.
func (a *Admin) ListGroups(ctx context.Context, tenantSlug string) ([]GroupRow, error) {
	var out []GroupRow
	err := a.changeGroups(ctx, tenantSlug, func(tx pgx.Tx, tenantID string) error {
		var err error
		out, err = listGroups(ctx, tx, tenantID, "")
		return err
	})
	return out, err
}

// changeMember runs one membership statement on (tenant, group, user). The cold
// epoch of the user moves with it, so no cached render outlives the membership.
func (a *Admin) changeMember(ctx context.Context, tenantSlug, ref, userRef, action, statement string) error {
	return a.changeGroups(ctx, tenantSlug, func(tx pgx.Tx, tenantID string) error {
		if err := lockGroup(ctx, tx, tenantID, ref); err != nil {
			return err
		}
		var userID string
		err := tx.QueryRow(ctx, "SELECT id::text FROM onemem.users WHERE tenant_id = $1 AND external_ref = $2",
			tenantID, userRef).Scan(&userID)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("user %q not found in tenant %q", userRef, tenantSlug)
		}
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, statement, tenantID, ref, userID)
		if err != nil {
			return fmt.Errorf("%s: %w", action, err)
		}
		if tag.RowsAffected() == 0 {
			return nil // already so
		}
		if _, err := tx.Exec(ctx, "UPDATE onemem.users SET epoch_cold = epoch_cold + 1 WHERE tenant_id = $1 AND id = $2",
			tenantID, userID); err != nil {
			return err
		}
		return appendAuditTx(ctx, tx, tenantID, "system", "cli", action, "group", ref, map[string]any{"user_id": userID})
	})
}

func (a *Admin) changeGroups(ctx context.Context, tenantSlug string, fn func(tx pgx.Tx, tenantID string) error) error {
	tx, err := a.conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var tenantID string
	err = tx.QueryRow(ctx, "SELECT id::text FROM onemem.tenants WHERE slug = $1", tenantSlug).Scan(&tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("tenant %q not found", tenantSlug)
	}
	if err != nil {
		return err
	}
	if err := fn(tx, tenantID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func lockGroup(ctx context.Context, tx pgx.Tx, tenantID, ref string) error {
	tag, err := tx.Exec(ctx, "SELECT 1 FROM onemem.groups WHERE tenant_id = $1 AND ref = $2 FOR UPDATE", tenantID, ref)
	if err == nil && tag.RowsAffected() == 0 {
		return fmt.Errorf("group %q not found", ref)
	}
	return err
}

// listGroups reads one group, or all of them when ref is empty.
func listGroups(ctx context.Context, tx pgx.Tx, tenantID, ref string) ([]GroupRow, error) {
	rows, err := tx.Query(ctx, `
		SELECT g.ref, g.name, g.created_at,
		       ARRAY(SELECT coalesce(u.external_ref, u.id::text) FROM onemem.group_members m
		               JOIN onemem.users u ON u.tenant_id = m.tenant_id AND u.id = m.user_id
		              WHERE m.tenant_id = g.tenant_id AND m.group_ref = g.ref ORDER BY 1),
		       (SELECT count(*) FROM onemem.skills s WHERE s.tenant_id = g.tenant_id AND s.owner_group = g.ref),
		       (SELECT count(*) FROM onemem.procedures p WHERE p.tenant_id = g.tenant_id AND p.owner_group = g.ref)
		  FROM onemem.groups g
		 WHERE g.tenant_id = $1 AND ($2 = '' OR g.ref = $2)
		 ORDER BY g.ref COLLATE "C"`, tenantID, ref)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (GroupRow, error) {
		var g GroupRow
		err := row.Scan(&g.Ref, &g.Name, &g.CreatedAt, &g.Members, &g.Skills, &g.Procedures)
		return g, err
	})
}
