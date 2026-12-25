package policy

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/huu-quyet/onemem/internal/domain"
)

// Narrow composes a tenant policy with a project policy. A project policy may
// only make the tenant policy stricter: budgets and limits are clamped to the
// smaller value, enable flags are ANDed, and confidence floors are raised to
// the larger value. Values that try to widen a tenant limit are ignored rather
// than rejected, so a project can never spend more than its tenant allows.
func Narrow(tenant, project Policy) Policy {
	out := tenant

	// Context budgets are independent ceilings that must stay consistent with
	// each other, so they are clamped and then re-validated by hand.
	out.Context.ModelWindowTokens = minInt(tenant.Context.ModelWindowTokens, project.Context.ModelWindowTokens)
	out.Context.ReservedOutputTokens = tenant.Context.ReservedOutputTokens
	out.Context.MaxInputTokens = minInt(tenant.Context.MaxInputTokens, project.Context.MaxInputTokens)
	room := out.Context.ModelWindowTokens - out.Context.ReservedOutputTokens
	if room > 0 && out.Context.MaxInputTokens > room {
		out.Context.MaxInputTokens = room
	}
	out.Context.RecallBudgetTokens = minInt(tenant.Context.RecallBudgetTokens, project.Context.RecallBudgetTokens)
	if out.Context.RecallBudgetTokens > out.Context.MaxInputTokens {
		out.Context.RecallBudgetTokens = out.Context.MaxInputTokens
	}
	out.Context.HistoryKeepTokens = minInt(tenant.Context.HistoryKeepTokens, project.Context.HistoryKeepTokens)
	if out.Context.HistoryKeepTokens > out.Context.MaxInputTokens {
		out.Context.HistoryKeepTokens = out.Context.MaxInputTokens
	}
	out.Context.BlockBudgetPct = narrowBlocks(tenant.Context.BlockBudgetPct, project.Context.BlockBudgetPct)

	// Compaction shapes the same window: a project may compact earlier, keep
	// less history, or target a smaller summary, never the reverse.
	if project.Compaction.TriggerTokens > 0 {
		out.Compaction.TriggerTokens = minInt(tenant.Compaction.TriggerTokens, project.Compaction.TriggerTokens)
	}
	if project.Compaction.TargetTokens > 0 {
		out.Compaction.TargetTokens = minInt(tenant.Compaction.TargetTokens, project.Compaction.TargetTokens)
	}
	if out.Compaction.TargetTokens >= out.Compaction.TriggerTokens {
		out.Compaction.TargetTokens = out.Compaction.TriggerTokens - 1
	}
	out.Compaction.KeepRecentTokens = minInt(tenant.Compaction.KeepRecentTokens, project.Compaction.KeepRecentTokens)
	if out.Compaction.KeepRecentTokens > out.Context.MaxInputTokens {
		out.Compaction.KeepRecentTokens = out.Context.MaxInputTokens
	}

	// Retrieval width is a budget too. rrf_k and mmr_lambda shape the ranking
	// rather than the spend, so the tenant value is kept.
	out.Retrieval.TopK = minInt(tenant.Retrieval.TopK, project.Retrieval.TopK)
	out.Retrieval.CandidateK = minInt(tenant.Retrieval.CandidateK, project.Retrieval.CandidateK)
	if out.Retrieval.CandidateK < out.Retrieval.TopK {
		out.Retrieval.CandidateK = out.Retrieval.TopK
	}
	out.Retrieval.Rerank = narrowRerank(tenant.Retrieval.Rerank, project.Retrieval.Rerank)
	out.Retrieval.Rewrite = narrowRewrite(tenant.Retrieval.Rewrite, project.Retrieval.Rewrite)
	out.Retrieval.C6 = narrowC6(tenant.Retrieval.C6, project.Retrieval.C6)

	// A project may not turn on a capability the tenant turned off.
	out.Capture.StrictCapture = tenant.Capture.StrictCapture && project.Capture.StrictCapture
	out.Capture.ExtractEnabled = tenant.Capture.ExtractEnabled && project.Capture.ExtractEnabled

	// The process limits that apply without a tenant value are not known here, so
	// a project cannot be proven stricter than them and is left out.
	if tenant.RateLimit != nil && project.RateLimit != nil {
		out.RateLimit = narrowRateLimit(tenant.RateLimit, project.RateLimit)
	}
	if tenant.Extract != nil || project.Extract != nil {
		out.Extract = narrowExtract(tenant.Extract, project.Extract)
	}
	if tenant.Models != nil || project.Models != nil {
		out.Models = narrowModels(tenant.Models, project.Models)
	}
	return out
}

// CombinedVersion folds the tenant and project versions into one policy
// version. Every cache key carries it, so a change in either layer invalidates
// the same entries without a second key segment.
func CombinedVersion(tenantVersion, projectVersion string) string {
	if projectVersion == "" {
		return tenantVersion
	}
	sum := sha256.Sum256([]byte(tenantVersion + ":" + projectVersion))
	return hex.EncodeToString(sum[:])[:12]
}

func minInt(a, b int) int {
	if b < a {
		return b
	}
	return a
}

func narrowBlocks(tenant, project map[string]int) map[string]int {
	out := make(map[string]int, len(tenant))
	for k, v := range tenant {
		out[k] = v
	}
	for k, v := range project {
		if cur, ok := out[k]; ok && v < cur {
			out[k] = v
		}
	}
	return out
}

func narrowRerank(tenant, project *RerankPolicy) *RerankPolicy {
	if tenant == nil {
		return nil
	}
	if project == nil {
		return tenant
	}
	out := *tenant
	out.Enabled = tenant.Enabled && project.Enabled
	if project.TopIn > 0 && project.TopIn < out.In() {
		out.TopIn = project.TopIn
	}
	if project.TopOut > 0 && project.TopOut < out.Out() {
		out.TopOut = project.TopOut
	}
	if project.TimeoutMS > 0 {
		cur := out.TimeoutMS
		if cur <= 0 {
			cur = DefaultRerankTimeoutMS
		}
		if project.TimeoutMS < cur {
			out.TimeoutMS = project.TimeoutMS
		}
	}
	if project.MaxDocChars > 0 && project.MaxDocChars < out.DocChars() {
		out.MaxDocChars = project.MaxDocChars
	}
	return &out
}

func narrowRewrite(tenant, project *RewritePolicy) *RewritePolicy {
	if tenant == nil {
		return nil
	}
	if project == nil {
		return tenant
	}
	out := *tenant
	out.Enabled = tenant.Enabled && project.Enabled
	if project.BudgetTokensPerDay != nil {
		if out.BudgetTokensPerDay == nil || *project.BudgetTokensPerDay < *out.BudgetTokensPerDay {
			v := *project.BudgetTokensPerDay
			out.BudgetTokensPerDay = &v
		}
	}
	return &out
}

func narrowC6(tenant, project *SemanticCachePolicy) *SemanticCachePolicy {
	if tenant == nil {
		return nil
	}
	if project == nil {
		return tenant
	}
	out := *tenant
	out.Enabled = tenant.Enabled && project.Enabled
	return &out
}

func narrowRateLimit(tenant, project *RateLimit) *RateLimit {
	out := *tenant
	if project.PerUserRPS != nil && out.PerUserRPS != nil && *project.PerUserRPS < *out.PerUserRPS {
		v := *project.PerUserRPS
		out.PerUserRPS = &v
	}
	if project.PerUserBurst != nil && out.PerUserBurst != nil && *project.PerUserBurst < *out.PerUserBurst {
		v := *project.PerUserBurst
		out.PerUserBurst = &v
	}
	return &out
}

// narrowBudget picks the smaller daily budget. Zero and unset mean unlimited,
// so they never beat a real limit.
func narrowBudget(tenant, project *int64) *int64 {
	if project == nil || *project <= 0 {
		return tenant
	}
	if tenant == nil || *tenant <= 0 || *project < *tenant {
		v := *project
		return &v
	}
	return tenant
}

// raiseFloor and lowerCap compare a project value with what is in force for the
// tenant: its own value, or the default when it left the field unset.
func raiseFloor(tenant, project *float64, def float64) *float64 {
	if project == nil || *project <= valueOr(tenant, def) {
		return tenant
	}
	v := *project
	return &v
}

func lowerCap(tenant, project *float64, def float64) *float64 {
	if project == nil || *project >= valueOr(tenant, def) {
		return tenant
	}
	v := *project
	return &v
}

func valueOr(v *float64, def float64) float64 {
	if v == nil {
		return def
	}
	return *v
}

func narrowExtract(tenant, project *ExtractPolicy) *ExtractPolicy {
	if tenant == nil {
		tenant = &ExtractPolicy{}
	}
	if project == nil {
		return tenant
	}
	out := *tenant
	out.BudgetTokensPerDay = narrowBudget(tenant.BudgetTokensPerDay, project.BudgetTokensPerDay)
	// Unset means off, so a project can only turn auto-accept off.
	if tenant.AutoAccept != nil && *tenant.AutoAccept && project.AutoAccept != nil && !*project.AutoAccept {
		off := false
		out.AutoAccept = &off
	}
	out.MinConfidence = raiseFloor(tenant.MinConfidence, project.MinConfidence, DefaultAutoAcceptConfidence)
	out.NoveltyThreshold = raiseFloor(tenant.NoveltyThreshold, project.NoveltyThreshold, DefaultNoveltyThreshold)
	out.DedupeThreshold = raiseFloor(tenant.DedupeThreshold, project.DedupeThreshold, DefaultDedupeThreshold)
	// A project may only slow reinforcement down, never make its facts gain
	// confidence faster than the tenant allows.
	out.ReinforceRate = lowerCap(tenant.ReinforceRate, project.ReinforceRate, domain.DefaultReinforceRate)
	return &out
}

func narrowModels(tenant, project *Models) *Models {
	if tenant == nil {
		tenant = &Models{}
	}
	if project == nil {
		return tenant
	}
	out := Models{}
	if tenant.Summary != nil || project.Summary != nil {
		s := SummaryModel{}
		if tenant.Summary != nil {
			s.Profile = tenant.Summary.Profile
			s.BudgetTokensPerDay = tenant.Summary.BudgetTokensPerDay
		}
		if project.Summary != nil {
			if s.Profile == "" {
				s.Profile = project.Summary.Profile
			}
			s.BudgetTokensPerDay = narrowBudget(s.BudgetTokensPerDay, project.Summary.BudgetTokensPerDay)
		}
		out.Summary = &s
	}
	return &out
}
