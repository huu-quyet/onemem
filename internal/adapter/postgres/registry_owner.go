package postgres

import (
	"fmt"

	"github.com/huu-quyet/onemem/internal/domain"
)

// readableRow limits a registry read to the caller's own rows and the shared
// ones. $1 is the tenant and $2 the user.
const readableRow = `tenant_id = $1 AND (user_id = $2 OR owner_kind <> 'user')`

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
	user        *string
}

func (o rowOwner) owner() domain.Owner { return domain.Owner{Kind: o.kind, AgentID: o.agent} }

// ownerFor resolves the owner of a new row and checks that the caller may write
// for it.
func ownerFor(s domain.Scope, in domain.Owner) (rowOwner, error) {
	owner, err := domain.NewOwner(in.Kind, in.AgentID)
	if err != nil {
		return rowOwner{}, fmt.Errorf("%w: %w", domain.ErrBadRegistryState, err)
	}
	if !owner.Shared() {
		return rowOwner{kind: owner.Kind, user: &s.UserID}, nil
	}
	if !s.CanShare {
		return rowOwner{}, domain.ErrShareRequired
	}
	return rowOwner{kind: owner.Kind, agent: owner.AgentID}, nil
}

// selectable narrows a search to the rows this caller would be given: an
// agent's rows only when acting as that agent, and no row hidden by an active
// one of the same name with a narrower owner. The outer table is aliased r;
// agentsColumn lists the agents a row applies to.
func selectable(where string, args []any, table, agentsColumn, agentID string) (string, []any) {
	args = append(args, agentID)
	a := fmt.Sprintf("$%d::text", len(args))
	return where + ` AND r.owner_agent IN ('', ` + a + `)
		AND NOT EXISTS (
		    SELECT 1 FROM ` + table + ` n
		     WHERE n.tenant_id = $1 AND n.name = r.name AND n.status = 'active'
		       AND (cardinality(n.` + agentsColumn + `) = 0 OR ` + a + ` = ANY(n.` + agentsColumn + `))
		       AND ((n.user_id = $2 AND r.owner_kind <> 'user')
		         OR (n.owner_kind = 'agent' AND n.owner_agent = ` + a + ` AND r.owner_kind = 'tenant')))`, args
}
