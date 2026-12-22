package recall

import (
	"context"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/usecase/assemble"
)

// prewarmQueries is how many of the user's recent queries are replayed when a
// session starts (context-pipeline.md §5.4).
const prewarmQueries = 3

// Cached reports whether warming anything is worthwhile.
func (s *Service) Cached() bool { return s.Caches.Cold != nil || s.Caches.Items != nil }

// Prewarm fills the caches a freshly started or resumed session will read. A
// failure only leaves the next recall as a miss.
func (s *Service) Prewarm(ctx context.Context, scope domain.Scope, resolved policy.Resolved) {
	snap := s.snapshot(ctx, scope, resolved)
	if s.Caches.Cold != nil {
		budget := resolved.Policy.Context.RecallBudgetTokens
		in := assemble.Input{Policy: resolved.Policy}
		in.Policy.Context.MaxInputTokens = budget
		if profile, ok, err := s.Store.ActiveProfile(ctx, scope); err == nil && ok {
			in.Profile = profile.Rendered
		}
		s.coldBlocks(ctx, snap, budget, in)
	}
	if s.Caches.Items == nil {
		return
	}
	queries, err := s.Store.RecentQueries(ctx, scope, scope.SessionID, prewarmQueries)
	if err != nil {
		return
	}
	for _, sample := range queries {
		// The default request, so the entry has the key an ordinary recall uses.
		if p, err := newPlan(Request{Query: sample.Text}, scope, resolved.Policy); err == nil {
			_, _, _ = s.items(ctx, snap, p)
		}
	}
}
