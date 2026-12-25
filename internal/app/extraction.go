package app

import (
	"context"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/usecase/consolidate"
	"github.com/huu-quyet/onemem/internal/usecase/extract"
)

// NewExtractor builds the extractor a policy asks for. A nil chatter stops after
// the heuristic tiers; a nil embedder disables semantic novelty.
func NewExtractor(pol policy.Policy, chatter llm.Chatter, embedder llm.Embedder, loc *time.Location) *extract.Extractor {
	return extract.New(extract.Config{
		Chatter:            chatter,
		Embedder:           embedder,
		PromptVersion:      extract.PromptVersion,
		Budget:             extractBudget(pol),
		BudgetCapability:   domain.CapabilityExtract,
		SkipShortRetention: true,
		Location:           loc,
		DedupeThreshold:    extractThreshold(pol, func(p *policy.ExtractPolicy) *float64 { return p.DedupeThreshold }),
		NoveltyThreshold:   extractThreshold(pol, func(p *policy.ExtractPolicy) *float64 { return p.NoveltyThreshold }),
	})
}

// extractSettings follows the policy of each job's tenant and project. Extractors
// are cheap to build: they hold the shared model clients and a few numbers.
func extractSettings(policies *policy.Resolver, chatter llm.Chatter, embedder llm.Embedder, loc *time.Location) func(context.Context, domain.Scope) consolidate.Settings {
	return func(ctx context.Context, scope domain.Scope) consolidate.Settings {
		resolved := policies.ForScope(ctx, scope.TenantID, scope.ScopeKey)
		return consolidate.Settings{
			Extractor: NewExtractor(resolved.Policy, chatter, embedder, loc),
			Rules:     ExtractRules(resolved.Policy),
			Disabled:  !resolved.Policy.Capture.ExtractEnabled,
			Version:   resolved.Version,
		}
	}
}

// extractBudget reads the per-user daily token budget for extraction. Zero means
// unlimited, which is what an unset policy grants.
func extractBudget(pol policy.Policy) int64 {
	if pol.Extract != nil && pol.Extract.BudgetTokensPerDay != nil && *pol.Extract.BudgetTokensPerDay > 0 {
		return *pol.Extract.BudgetTokensPerDay
	}
	return 0
}

// extractThreshold reads one optional 0..1 knob, ignoring an out-of-range value so
// a typo falls back to the documented default instead of disabling the tier.
func extractThreshold(pol policy.Policy, pick func(*policy.ExtractPolicy) *float64) float64 {
	if pol.Extract == nil {
		return 0
	}
	if v := pick(pol.Extract); v != nil && *v > 0 && *v <= 1 {
		return *v
	}
	return 0
}

// ExtractRules maps the policy onto the consolidation rules. Without a policy
// block every candidate waits for review.
func ExtractRules(pol policy.Policy) consolidate.Rules {
	rules := consolidate.DefaultRules()
	if pol.Extract == nil {
		return rules
	}
	if pol.Extract.AutoAccept != nil {
		rules.AutoAccept = *pol.Extract.AutoAccept
	}
	if v := pol.Extract.MinConfidence; v != nil && *v >= 0 && *v <= 1 {
		rules.MinConfidence = *v
	}
	if v := pol.Extract.ReinforceRate; v != nil && *v > 0 && *v <= 1 {
		rules.ReinforceRate = *v
	}
	return rules
}
