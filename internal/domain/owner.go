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
	OwnerAgent  = "agent"
	OwnerTenant = "tenant"
)

// ErrShareRequired reports a write to memory shared beyond the caller by a
// principal that may only change its own.
var ErrShareRequired = errors.New("share_required")

var agentKeyPattern = regexp.MustCompile("^[a-z][a-z0-9-]{1,31}$")

// Owner says whose memory a registry row is: one user's, every user's of one
// agent, or the whole tenant's. The agent is a routing label, not a security
// boundary: any user of the tenant may act through any agent.
type Owner struct {
	Kind    string
	AgentID string // set only for OwnerAgent
}

// NewOwner validates an owner; an empty kind means the calling user.
func NewOwner(kind, agentID string) (Owner, error) {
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
	default:
		return Owner{}, fmt.Errorf("owner must be user, agent or tenant, not %q", kind)
	}
}

// Shared reports whether the row belongs to more than one user.
func (o Owner) Shared() bool { return o.Kind == OwnerAgent || o.Kind == OwnerTenant }
