package memory

import (
	"context"
	"errors"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/usecase/assemble"
)

// ErrConfirmationRequired reports a promotion that arrived without the explicit
// confirmation flag. Activation is never automatic.
var ErrConfirmationRequired = errors.New("registry promotion requires confirmation")

// selectProcedure returns at most one procedure: the registry never injects two
// procedures in the same turn, so the top hit is the only hit.
func (r Registry) selectProcedure(ctx context.Context, scope domain.Scope, text string, vec []float32) (*assemble.Procedure, float64, error) {
	hits, err := r.Store.SearchProcedures(ctx, scope, domain.RegistryQuery{
		Statuses: []string{domain.RegistryActive},
		AgentID:  scope.AgentID,
		Limit:    1,
	}, text, vec)
	if err != nil {
		return nil, 0, err
	}
	if len(hits) == 0 {
		return nil, 0, nil
	}
	p := hits[0].Procedure
	return &assemble.Procedure{
		ID:       p.ID,
		Name:     p.Name,
		Goal:     p.Goal,
		Steps:    p.Steps,
		Branches: p.Branches,
		Guards:   p.Guards,
	}, hits[0].Score, nil
}

// PromoteGate is the evidence floor a procedure must clear before activation.
type PromoteGate struct {
	MinRuns int
	MinRate float64
}

// PromoteSkill activates one skill version. Skills carry no run ledger, so the
// gate is the explicit confirmation alone.
func (r Registry) PromoteSkill(ctx context.Context, scope domain.Scope, id string, confirmed bool) (domain.Skill, error) {
	if !confirmed {
		return domain.Skill{}, ErrConfirmationRequired
	}
	return r.Store.PromoteSkill(ctx, scope, id)
}

// PromoteProcedure activates one procedure version once it has recorded enough
// shadow evidence. The confirmation flag is mandatory: nothing promotes a
// procedure without a human or CLI explicitly asking for it.
func (r Registry) PromoteProcedure(ctx context.Context, scope domain.Scope, id string, gate PromoteGate, confirmed bool) (domain.Procedure, error) {
	if !confirmed {
		return domain.Procedure{}, ErrConfirmationRequired
	}
	return r.Store.PromoteProcedure(ctx, scope, id, gate.MinRuns, gate.MinRate)
}

// DeprecateSkill retires one skill version.
func (r Registry) DeprecateSkill(ctx context.Context, scope domain.Scope, id string) (domain.Skill, error) {
	return r.Store.DeprecateSkill(ctx, scope, id)
}

// DeprecateProcedure retires one procedure version.
func (r Registry) DeprecateProcedure(ctx context.Context, scope domain.Scope, id string) (domain.Procedure, error) {
	return r.Store.DeprecateProcedure(ctx, scope, id)
}
