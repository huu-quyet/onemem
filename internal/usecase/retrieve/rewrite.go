package retrieve

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/domain/tokens"
)

const (
	defaultRewriteTimeout  = 2 * time.Second
	defaultRewriteMaxToken = 64
	rewriteMaxRunes        = 512
)

// Rewriter expands a recall query into a wording that may retrieve more
// memories. It is off unless the tenant policy enables it, it never fails a
// recall, and it stops calling the model once the tenant's daily budget is
// spent.
type Rewriter struct {
	Chatter   llm.Chatter
	Timeout   time.Duration
	MaxTokens int
	budget    budgetLedger
}

// NewRewriter wraps a chat client. A nil chatter keeps the stage disabled.
func NewRewriter(c llm.Chatter) *Rewriter {
	return &Rewriter{Chatter: c, Timeout: defaultRewriteTimeout, MaxTokens: defaultRewriteMaxToken}
}

// DegradedRewrite means the model that should have rewritten the query failed.
const DegradedRewrite = "rewrite_unavailable"

// Rewrite returns the rewritten query, or the original query when the policy is
// off, the budget is exhausted, or the model returns nothing usable. The code is
// DegradedRewrite when the model failed, else empty.
func (r *Rewriter) Rewrite(ctx context.Context, tenantID, query string, rp *policy.RewritePolicy) (text, code string) {
	if r == nil || r.Chatter == nil || rp == nil || !rp.Enabled {
		return query, ""
	}
	if rp.BudgetTokensPerDay == nil || *rp.BudgetTokensPerDay <= 0 {
		return query, ""
	}
	limit := *rp.BudgetTokensPerDay
	maxTokens := r.MaxTokens
	if maxTokens <= 0 {
		maxTokens = defaultRewriteMaxToken
	}

	// Charge an upper-bound estimate before the call so a hanging provider
	// cannot overspend; settle to the reported usage afterwards.
	estimate := int64(tokens.Estimate(query) + maxTokens)
	if !r.budget.allow(tenantID, estimate, limit) {
		return query, ""
	}

	timeout := r.Timeout
	if timeout <= 0 {
		timeout = defaultRewriteTimeout
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	temperature := 0.0
	resp, err := r.Chatter.Chat(rctx, llm.ChatRequest{
		Messages: []llm.Message{
			{Role: "system", Content: "Rewrite the user's search query so it retrieves the same memories with different wording. Reply with the rewritten query only: no quotes, no labels, no explanation."},
			{Role: "user", Content: query},
		},
		Temperature: &temperature,
		MaxTokens:   maxTokens,
	})
	if err != nil {
		return query, DegradedRewrite
	}
	if used := int64(resp.InputTokens + resp.OutputTokens); used > 0 {
		r.budget.settle(tenantID, estimate, used)
	}
	if clean := cleanRewrite(resp.Text, query); clean != "" {
		return clean, ""
	}
	return query, ""
}

// cleanRewrite keeps only a single short line; anything else falls back.
func cleanRewrite(text, original string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	if i := strings.IndexByte(text, '\n'); i >= 0 {
		text = strings.TrimSpace(text[:i])
	}
	text = strings.Trim(text, "\"'`\u201c\u201d")
	text = strings.TrimSpace(text)
	if text == "" || len([]rune(text)) > rewriteMaxRunes || strings.EqualFold(text, strings.TrimSpace(original)) {
		return ""
	}
	return text
}

// budgetLedger counts spent tokens per tenant per UTC day. It is process-local:
// one serve process owns one hot path.
type budgetLedger struct {
	mu   sync.Mutex
	day  string
	used map[string]int64
}

func (l *budgetLedger) allow(tenantID string, n, limit int64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	today := time.Now().UTC().Format("2006-01-02")
	if l.day != today {
		l.day = today
		l.used = make(map[string]int64)
	}
	if l.used[tenantID]+n > limit {
		return false
	}
	l.used[tenantID] += n
	return true
}

func (l *budgetLedger) settle(tenantID string, charged, actual int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if actual == charged {
		return
	}
	l.used[tenantID] += actual - charged
	if l.used[tenantID] < 0 {
		l.used[tenantID] = 0
	}
}
