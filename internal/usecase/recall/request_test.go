package recall

import (
	"testing"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/policy"
)

// A request may narrow the tenant policy, never widen it.
func TestPlanCapsBudgetAtTenantPolicy(t *testing.T) {
	pol := policy.Default()
	pol.Context.RecallBudgetTokens = 2048
	for asked, want := range map[int]int{8000: 2048, 1500: 1500, 0: 2048} {
		p, err := newPlan(Request{Query: "x", Budget: asked}, domain.Scope{}, pol)
		if err != nil || p.budget != want {
			t.Errorf("budget for %d = %d, %v; want %d", asked, p.budget, err, want)
		}
	}
}
