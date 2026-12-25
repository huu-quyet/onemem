package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
)

// readableRow limits a registry read to the caller's own rows, those of the
// caller's groups and the ones shared more widely. $1 is the tenant and $2 the
// user. The embedding worker has no user and reads the rows of every group; a
// request always has one.
const readableRow = `tenant_id = $1 AND (user_id = $2 OR owner_kind IN ('agent', 'tenant')
	OR (owner_kind = 'group' AND ($2::uuid IS NULL OR owner_group ` + callersGroup + `)))`

// callersGroup follows the column that holds a group ref. The caller belongs to
// the groups its credential asserted for this transaction (see withTenant) and to
// the stored ones. Without either it matches nothing.
const callersGroup = `IN (
	SELECT unnest(string_to_array(current_setting('onemem.groups', true), ' '))
	UNION ALL
	SELECT m.group_ref FROM onemem.group_members m WHERE m.tenant_id = $1 AND m.user_id = $2)`

// userArg is the caller for a uuid parameter. The embedding worker has no user
// when it handles a shared row; NULL then matches nobody's own rows.
func userArg(s domain.Scope) any { return nullable(s.UserID) }

// nullable stores an empty string as NULL.
func nullable(id string) any {
	if id == "" {
		return nil
	}
	return id
}

// rowOwner is the stored form of domain.Owner.
type rowOwner struct {
	kind, agent string
	group, user *string
}

func (o rowOwner) owner() domain.Owner {
	out := domain.Owner{Kind: o.kind, AgentID: o.agent}
	if o.group != nil {
		out.GroupRef = *o.group
	}
	return out
}

// ownerFor resolves the owner of a new row and checks that the caller may write
// for it.
func ownerFor(s domain.Scope, in domain.Owner) (rowOwner, error) {
	owner, err := domain.NewOwner(in.Kind, in.AgentID, in.GroupRef)
	if err != nil {
		return rowOwner{}, fmt.Errorf("%w: %w", domain.ErrBadRegistryState, err)
	}
	if !owner.Shared() {
		return rowOwner{kind: owner.Kind, user: &s.UserID}, nil
	}
	if !s.CanShare {
		return rowOwner{}, domain.ErrShareRequired
	}
	out := rowOwner{kind: owner.Kind, agent: owner.AgentID}
	if owner.GroupRef != "" {
		out.group = &owner.GroupRef
	}
	return out, nil
}

// joinGroup checks that the caller belongs to the group that will own a row. A
// group the credential vouches for is recorded on its first use. Any other has to
// have the user as a stored member.
func joinGroup(ctx context.Context, tx pgx.Tx, s domain.Scope, owner rowOwner) error {
	if owner.group == nil {
		return nil
	}
	if s.Groups.Has(*owner.group) {
		_, err := tx.Exec(ctx, `
			INSERT INTO onemem.groups (tenant_id, ref, name) VALUES ($1, $2, $2)
			ON CONFLICT (tenant_id, ref) DO NOTHING`, s.TenantID, *owner.group)
		return err
	}
	var member bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM onemem.group_members
		                WHERE tenant_id = $1 AND group_ref = $2 AND user_id = $3)`,
		s.TenantID, *owner.group, userArg(s)).Scan(&member); err != nil {
		return err
	}
	if !member {
		return domain.ErrGroupNotFound
	}
	return nil
}

// selectable narrows a search to the rows this caller would be given: an
// agent's rows only when acting as that agent, and no row hidden by an active
// one of the same name with a narrower owner. Of two groups the greater ref counts
// as narrower, so that an org path yields to the paths below it. The outer table
// is aliased r; agentsColumn lists the agents a row applies to.
func selectable(where string, args []any, table, agentsColumn, agentID string) (string, []any) {
	args = append(args, agentID)
	a := fmt.Sprintf("$%d::text", len(args))
	return where + ` AND r.owner_agent IN ('', ` + a + `)
		AND NOT EXISTS (
		    SELECT 1 FROM ` + table + ` n
		     WHERE n.tenant_id = $1 AND n.name = r.name AND n.status = 'active'
		       AND (cardinality(n.` + agentsColumn + `) = 0 OR ` + a + ` = ANY(n.` + agentsColumn + `))
		       AND ((n.user_id = $2 AND r.owner_kind <> 'user')
		         OR (n.owner_kind = 'group' AND n.owner_group ` + callersGroup + `
		             AND (r.owner_kind IN ('agent', 'tenant') OR n.owner_group COLLATE "C" > r.owner_group COLLATE "C"))
		         OR (n.owner_kind = 'agent' AND n.owner_agent = ` + a + ` AND r.owner_kind = 'tenant')))`, args
}
