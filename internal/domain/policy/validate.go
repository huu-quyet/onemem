package policy

import (
	"fmt"
	"sort"
	"strings"
)

// FieldError reports a validation failure with the JSON field path.
type FieldError struct {
	Field   string
	Message string
}

func (e *FieldError) Error() string {
	if e.Field == "" {
		return e.Message
	}
	return e.Field + ": " + e.Message
}

func fieldErr(field, format string, args ...any) error {
	return &FieldError{Field: field, Message: fmt.Sprintf(format, args...)}
}

// Validate enforces the policy rules described in docs/configuration.md.
func Validate(p Policy) error {
	if p.SchemaVersion != 1 {
		return fieldErr("schema_version", "must be 1, got %d", p.SchemaVersion)
	}
	if p.Storage.Export.Format != "" && p.Storage.Export.Format != "markdown" && p.Storage.Export.Format != "json" {
		return fieldErr("storage.export.format", "must be markdown or json, got %q", p.Storage.Export.Format)
	}

	ctx := p.Context
	if ctx.ModelWindowTokens < 1024 {
		return fieldErr("context.model_window_tokens", "must be >= 1024, got %d", ctx.ModelWindowTokens)
	}
	if ctx.ReservedOutputTokens < 0 {
		return fieldErr("context.reserved_output_tokens", "must be >= 0")
	}
	if ctx.MaxInputTokens < 1024 {
		return fieldErr("context.max_input_tokens", "must be >= 1024, got %d", ctx.MaxInputTokens)
	}
	if ctx.MaxInputTokens > ctx.ModelWindowTokens-ctx.ReservedOutputTokens {
		return fieldErr("context.max_input_tokens",
			"must be <= model_window_tokens - reserved_output_tokens (%d)", ctx.ModelWindowTokens-ctx.ReservedOutputTokens)
	}
	if ctx.RecallBudgetTokens < 1024 || ctx.RecallBudgetTokens > ctx.MaxInputTokens {
		return fieldErr("context.recall_budget_tokens",
			"must be between 1024 and max_input_tokens (%d), got %d", ctx.MaxInputTokens, ctx.RecallBudgetTokens)
	}
	if ctx.HistoryKeepTokens < 0 || ctx.HistoryKeepTokens > ctx.MaxInputTokens {
		return fieldErr("context.history_keep_tokens",
			"must be between 0 and max_input_tokens (%d), got %d", ctx.MaxInputTokens, ctx.HistoryKeepTokens)
	}

	sum := 0
	keys := make([]string, 0, len(ctx.BlockBudgetPct))
	for k := range ctx.BlockBudgetPct {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := ctx.BlockBudgetPct[k]
		if !blockKeys[k] {
			return fieldErr("context.block_budget_pct."+k, "unknown block")
		}
		if v < 0 || v > 100 {
			return fieldErr("context.block_budget_pct."+k, "must be between 0 and 100, got %d", v)
		}
		sum += v
	}
	if sum > 100 {
		return fieldErr("context.block_budget_pct", "sums to %d, must be <= 100", sum)
	}

	switch p.Compaction.Mode {
	case "host", "hub", "off":
	default:
		return fieldErr("compaction.mode", "must be host, hub or off, got %q", p.Compaction.Mode)
	}
	if p.Compaction.TriggerTokens <= 0 {
		return fieldErr("compaction.trigger_tokens", "must be positive")
	}
	if p.Compaction.TargetTokens <= 0 {
		return fieldErr("compaction.target_tokens", "must be positive")
	}
	if p.Compaction.TargetTokens >= p.Compaction.TriggerTokens {
		return fieldErr("compaction.target_tokens", "must be < trigger_tokens (%d)", p.Compaction.TriggerTokens)
	}
	if p.Compaction.KeepRecentTokens < 0 || p.Compaction.KeepRecentTokens > ctx.MaxInputTokens {
		return fieldErr("compaction.keep_recent_tokens", "must be between 0 and max_input_tokens")
	}

	if p.Retrieval.TopK < 1 || p.Retrieval.TopK > 50 {
		return fieldErr("retrieval.top_k", "must be between 1 and 50, got %d", p.Retrieval.TopK)
	}
	if p.Retrieval.CandidateK < p.Retrieval.TopK {
		return fieldErr("retrieval.candidate_k", "must be >= top_k")
	}
	if p.Retrieval.RRFK < 1 {
		return fieldErr("retrieval.rrf_k", "must be >= 1")
	}
	if p.Retrieval.MMRLambda < 0 || p.Retrieval.MMRLambda > 1 {
		return fieldErr("retrieval.mmr_lambda", "must be between 0 and 1")
	}
	if r := p.Retrieval.Rerank; r != nil {
		if r.TopIn < 0 || r.TopIn > 50 {
			return fieldErr("retrieval.rerank.top_in", "must be between 0 and 50, got %d", r.TopIn)
		}
		if r.TopOut < 0 || r.TopOut > r.In() {
			return fieldErr("retrieval.rerank.top_out", "must be between 0 and top_in (%d), got %d", r.In(), r.TopOut)
		}
		if r.TimeoutMS < 0 || r.TimeoutMS > 5000 {
			return fieldErr("retrieval.rerank.timeout_ms", "must be between 0 and 5000, got %d", r.TimeoutMS)
		}
		if r.MaxDocChars != 0 && (r.MaxDocChars < MinRerankMaxDocChars || r.MaxDocChars > MaxRerankMaxDocChars) {
			return fieldErr("retrieval.rerank.max_doc_chars", "must be 0 (default %d) or between %d and %d, got %d",
				DefaultRerankMaxDocChars, MinRerankMaxDocChars, MaxRerankMaxDocChars, r.MaxDocChars)
		}
	}
	if w := p.Retrieval.Rewrite; w != nil {
		if w.BudgetTokensPerDay != nil && *w.BudgetTokensPerDay < 0 {
			return fieldErr("retrieval.rewrite.budget_tokens_per_day", "must be >= 0")
		}
		if w.Enabled && (w.BudgetTokensPerDay == nil || *w.BudgetTokensPerDay <= 0) {
			return fieldErr("retrieval.rewrite.budget_tokens_per_day", "must be positive when rewrite is enabled")
		}
	}
	if r := p.Registry; r != nil {
		if r.PromoteMinRuns != nil && (*r.PromoteMinRuns < 0 || *r.PromoteMinRuns > 100) {
			return fieldErr("registry.promote_min_runs", "must be between 0 and 100, got %d", *r.PromoteMinRuns)
		}
		if r.PromoteMinUsers != nil && (*r.PromoteMinUsers < 0 || *r.PromoteMinUsers > 100) {
			return fieldErr("registry.promote_min_users", "must be between 0 and 100, got %d", *r.PromoteMinUsers)
		}
		if r.PromoteMinRate != nil && (*r.PromoteMinRate < 0 || *r.PromoteMinRate > 1) {
			return fieldErr("registry.promote_min_rate", "must be between 0 and 1")
		}
		if r.MaxSkills != nil && (*r.MaxSkills < 0 || *r.MaxSkills > DefaultMaxSkills) {
			return fieldErr("registry.max_skills", "must be between 0 and %d, got %d", DefaultMaxSkills, *r.MaxSkills)
		}
	}
	return nil
}

// describe joins validation messages for CLI output.
func describe(err error) string {
	if err == nil {
		return ""
	}
	return strings.TrimSpace(err.Error())
}
