package memory

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/domain/tokens"
)

// Summary is one compaction summary. Degraded carries the model codes that made
// the summarizer fall back; compaction itself never fails because a model did.
type Summary struct {
	Text          string
	Tokens        int
	Model         string
	PromptVersion string
	Degraded      []string
}

// Summarizer produces the text that replaces a session's covered history. Every
// implementation must return a bounded, deterministic-on-failure summary.
type Summarizer interface {
	Summarize(ctx context.Context, scope domain.Scope, events []event.Event, target int) Summary
}

// Heuristic is the default summarizer: the first sentence of the newest turns
// that fit the budget, then tool statistics. It needs no model and never degrades.
type Heuristic struct{}

// Summarize implements Summarizer.
func (Heuristic) Summarize(_ context.Context, _ domain.Scope, events []event.Event, target int) Summary {
	text, tok := Summarize(events, target)
	return Summary{Text: text, Tokens: tok, Model: "heuristic"}
}

// LLM summarizes with a chat model and falls back to Heuristic on any failure:
// no model, budget exhausted, timeout, or a bad response.
type LLM struct {
	Chatter        llm.Chatter
	PromptVersion  string
	MaxInputTokens int
	MaxTokens      int
	Timeout        time.Duration
	// Budget charges DailyTokens per user and day; ForPolicy sets the limit from
	// the tenant's policy, and zero means unlimited.
	Budget      Charger
	DailyTokens int64
}

// Charger charges tokens against a daily cap and reports whether they fit.
type Charger interface {
	TakeBudget(ctx context.Context, scope domain.Scope, capability string, day time.Time, tokens, budget int64) (bool, error)
}

// DegradedBudgetStore means the budget could not be charged, so the model was
// not called.
const DegradedBudgetStore = "summary_budget_unavailable"

// DefaultSummaryTimeout bounds one summarization call.
const DefaultSummaryTimeout = 20 * time.Second

// Summarize implements Summarizer.
func (l *LLM) Summarize(ctx context.Context, scope domain.Scope, events []event.Event, target int) Summary {
	fallback := func(reason string) Summary {
		out := Heuristic{}.Summarize(ctx, scope, events, target)
		if reason != "" {
			out.Degraded = append(out.Degraded, reason)
		}
		return out
	}
	if l == nil || l.Chatter == nil {
		return fallback(llm.CodeNoSummaryModel)
	}
	prompt, promptTokens := transcript(events, l.maxInput())
	if prompt == "" {
		return fallback("")
	}
	if l.Budget != nil && l.DailyTokens > 0 {
		ok, err := l.Budget.TakeBudget(ctx, scope, "summary", time.Now().UTC(), int64(promptTokens), l.DailyTokens)
		if err != nil {
			return fallback(DegradedBudgetStore)
		}
		if !ok {
			return fallback(llm.CodeBudgetExhausted)
		}
	}
	timeout := l.Timeout
	if timeout <= 0 {
		timeout = DefaultSummaryTimeout
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	maxTokens := l.MaxTokens
	if maxTokens <= 0 {
		maxTokens = target
	}
	resp, err := l.Chatter.Chat(cctx, llm.ChatRequest{
		Messages: []llm.Message{
			{Role: "system", Content: summarySystemPrompt},
			{Role: "user", Content: prompt},
		},
		MaxTokens: maxTokens,
	})
	if err != nil {
		switch {
		case llm.IsCode(err, llm.CodeTimeout):
			// The model client codes every deadline as embed_timeout; for a
			// chat call the caller-facing code is summary_timeout.
			return fallback(llm.CodeSummaryTimeout)
		case llm.IsCode(err, llm.CodeBudgetExhausted):
			return fallback(llm.CodeBudgetExhausted)
		default:
			return fallback(llm.CodeUnavailable)
		}
	}
	text := strings.TrimSpace(resp.Text)
	if text == "" {
		return fallback(llm.CodeUnavailable)
	}
	if n := tokens.Estimate(text); n > target {
		text = truncateRunes(text, target*4)
	}
	return Summary{Text: text, Tokens: tokens.Estimate(text), Model: l.Chatter.Model(), PromptVersion: l.PromptVersion}
}

// SummaryProfileName is the only process-plane chat profile a policy can name
// today (`models.summary.profile`); an empty name selects it too.
const SummaryProfileName = "summary"

// ForPolicy returns the summarizer a tenant policy selects. The policy may only
// name a process-plane profile: "" or "summary" uses the configured model,
// "none" opts the tenant out (heuristic, no degrade), and any other name is a
// profile this process does not have, so the heuristic runs with
// no_summary_model. The second value is that degrade code, if any.
func ForPolicy(configured Summarizer, pol policy.Policy) (Summarizer, string) {
	profile := ""
	if pol.Models != nil && pol.Models.Summary != nil {
		profile = strings.TrimSpace(pol.Models.Summary.Profile)
	}
	switch profile {
	case "", SummaryProfileName:
		if configured == nil {
			return Heuristic{}, llm.CodeNoSummaryModel
		}
		if model, ok := configured.(*LLM); ok && model != nil {
			limited := *model
			limited.DailyTokens = 0
			if pol.Models != nil && pol.Models.Summary != nil && pol.Models.Summary.BudgetTokensPerDay != nil {
				limited.DailyTokens = *pol.Models.Summary.BudgetTokensPerDay
			}
			return &limited, ""
		}
		return configured, ""
	case "none":
		return Heuristic{}, ""
	default:
		return Heuristic{}, llm.CodeNoSummaryModel
	}
}

func (l *LLM) maxInput() int {
	if l.MaxInputTokens > 0 {
		return l.MaxInputTokens
	}
	return 6000
}

// SummaryPromptVersion names the summary system prompt below. Bump it when the
// prompt text changes so recorded summaries can be traced to the wording that
// produced them.
const SummaryPromptVersion = "summary-v1"

const summarySystemPrompt = "You compress one coding-agent session for later recall. " +
	"Keep decisions, facts about the user and the repository, file paths, open tasks and failures. " +
	"Write 5-12 short bullet points, no preamble, no repetition."

// transcript renders the newest user and assistant turns that fit maxTokens, in
// the order they were said. The end of a session holds its open tasks and final
// decisions, so the beginning is what a long session loses.
func transcript(events []event.Event, maxTokens int) (string, int) {
	var lines []string
	used := 0
	for i := len(events) - 1; i >= 0; i-- {
		ev := &events[i]
		if !spoken(ev) {
			continue
		}
		line := string(ev.Role) + ": " + strings.TrimSpace(*ev.Content)
		n := tokens.Estimate(line)
		if used+n > maxTokens && used > 0 {
			break
		}
		lines = append(lines, line)
		used += n
	}
	slices.Reverse(lines)
	return strings.Join(lines, "\n"), used
}

// spoken reports whether an event is a user or assistant turn with text.
func spoken(ev *event.Event) bool {
	return ev.Kind == event.KindTurn && ev.Content != nil && strings.TrimSpace(*ev.Content) != "" &&
		(ev.Role == event.RoleUser || ev.Role == event.RoleAssistant)
}

func truncateRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return fmt.Sprint(string(r[:n]), "…")
}
