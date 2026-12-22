package memory

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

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
	Summarize(ctx context.Context, events []event.Event, target int) Summary
}

// Heuristic is the default summarizer: first sentence of every turn until the
// budget, then tool statistics. It needs no model and never degrades.
type Heuristic struct{}

// Summarize implements Summarizer.
func (Heuristic) Summarize(_ context.Context, events []event.Event, target int) Summary {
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
	Budget         *DailyBudget
}

// DefaultSummaryTimeout bounds one summarization call.
const DefaultSummaryTimeout = 20 * time.Second

// Summarize implements Summarizer.
func (l *LLM) Summarize(ctx context.Context, events []event.Event, target int) Summary {
	fallback := func(reason string) Summary {
		out := Heuristic{}.Summarize(ctx, events, target)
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
	if l.Budget != nil && !l.Budget.Take(int64(promptTokens)) {
		return fallback(llm.CodeBudgetExhausted)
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

// transcript renders the session as a bounded user/assistant transcript.
func transcript(events []event.Event, maxTokens int) (string, int) {
	var b strings.Builder
	used := 0
	for i := range events {
		ev := &events[i]
		if ev.Kind != event.KindTurn || ev.Content == nil || *ev.Content == "" {
			continue
		}
		if ev.Role != event.RoleUser && ev.Role != event.RoleAssistant {
			continue
		}
		line := string(ev.Role) + ": " + strings.TrimSpace(*ev.Content)
		n := tokens.Estimate(line)
		if used+n > maxTokens && used > 0 {
			break
		}
		b.WriteString(line)
		b.WriteByte('\n')
		used += n
	}
	return strings.TrimSpace(b.String()), used
}

// DailyBudget caps how many model tokens compaction may spend per UTC day. The
// counter is process-local: a restart forgets the day's spend, which is
// acceptable for a safety valve, not an accounting ledger.
type DailyBudget struct {
	mu    sync.Mutex
	day   string
	used  int64
	limit int64
}

// NewDailyBudget returns a budget of limit tokens per UTC day. A non-positive
// limit disables the cap.
func NewDailyBudget(limit int64) *DailyBudget { return &DailyBudget{limit: limit} }

// Take reserves n tokens when the day's budget allows it.
func (d *DailyBudget) Take(n int64) bool {
	if d == nil || d.limit <= 0 {
		return true
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	day := time.Now().UTC().Format("2006-01-02")
	if d.day != day {
		d.day, d.used = day, 0
	}
	if d.used+n > d.limit {
		return false
	}
	d.used += n
	return true
}

// Used reports the tokens spent today, for status output and tests.
func (d *DailyBudget) Used() int64 {
	if d == nil {
		return 0
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.day != time.Now().UTC().Format("2006-01-02") {
		return 0
	}
	return d.used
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
