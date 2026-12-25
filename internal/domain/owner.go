package domain

import (
	"errors"
	"fmt"
	"regexp"
)

// Owner kinds, narrowest first. When two active rows share a name, the narrower
// owner wins for the callers that see both.
const (
	OwnerUser   = "user"
	OwnerGroup  = "group"
	OwnerAgent  = "agent"
	OwnerTenant = "tenant"
)

// ErrShareRequired reports a write to memory shared beyond the caller by a
// principal that may only change its own.
var ErrShareRequired = errors.New("share_required")

var agentKeyPattern = regexp.MustCompile("^[a-z][a-z0-9-]{1,31}$")

// Owner says whose memory a registry row is: one user's, one group's, every
// user's of one agent, or the whole tenant's. A group is a security boundary:
// only its members see its rows. The agent is a routing label and not a boundary:
// any user of the tenant may act through any agent.
type Owner struct {
	Kind     string
	AgentID  string // set only for OwnerAgent
	GroupRef string // set only for OwnerGroup
}

// NewOwner validates an owner; an empty kind means the calling user. The agent
// is ignored for other kinds, because every request has one. A group is not: a
// caller who names one must not end up sharing with somebody else.
func NewOwner(kind, agentID, groupRef string) (Owner, error) {
	if groupRef != "" && kind != OwnerGroup {
		return Owner{}, fmt.Errorf("an owner group needs owner %q, not %q", OwnerGroup, kind)
	}
	switch kind {
	case "", OwnerUser:
		return Owner{Kind: OwnerUser}, nil
	case OwnerTenant:
		return Owner{Kind: OwnerTenant}, nil
	case OwnerAgent:
		if !agentKeyPattern.MatchString(agentID) {
			return Owner{}, fmt.Errorf("owner %q needs a valid agent id, got %q", kind, agentID)
		}
		return Owner{Kind: OwnerAgent, AgentID: agentID}, nil
	case OwnerGroup:
		if !ValidExternalRef(groupRef) {
			return Owner{}, fmt.Errorf("owner %q needs a group of 1 to %d printable ASCII characters without spaces", kind, maxExternalRef)
		}
		return Owner{Kind: OwnerGroup, GroupRef: groupRef}, nil
	default:
		return Owner{}, fmt.Errorf("owner must be user, group, agent or tenant, not %q", kind)
	}
}

// Shared reports whether the row belongs to more than one user.
func (o Owner) Shared() bool {
	return o.Kind == OwnerGroup || o.Kind == OwnerAgent || o.Kind == OwnerTenant
}
