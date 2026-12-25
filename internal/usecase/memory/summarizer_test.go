package memory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/domain/policy"
)

type stubChatter struct {
	resp  llm.ChatResponse
	err   error
	calls int
}

func (s *stubChatter) Model() string { return "stub-chat" }
func (s *stubChatter) Chat(context.Context, llm.ChatRequest) (llm.ChatResponse, error) {
	s.calls++
	return s.resp, s.err
}

type stubBudget struct{ err error }

func (b stubBudget) TakeBudget(_ context.Context, _ domain.Scope, _ string, _ time.Time, tokens, budget int64) (bool, error) {
	return tokens <= budget, b.err
}

func sessionEvents() []event.Event {
	turn := func(role event.Role, text string) event.Event {
		return event.Event{Kind: event.KindTurn, Role: role, Content: &text}
	}
	return []event.Event{
		turn(event.RoleUser, "We decided to use PostgreSQL 16 with pgvector for the hub."),
		turn(event.RoleAssistant, "Noted. I will pin pgvector and add the migration."),
	}
}

func TestLLMSummarizerDegradesWithSummaryCodes(t *testing.T) {
	cases := []struct {
		name string
		llm  *LLM
		want string
	}{
		{"no model", &LLM{}, llm.CodeNoSummaryModel},
		{"timeout", &LLM{Chatter: &stubChatter{err: &llm.Error{Code: llm.CodeTimeout, Message: "deadline"}}}, llm.CodeSummaryTimeout},
		{"provider error", &LLM{Chatter: &stubChatter{err: &llm.Error{Code: llm.CodeUnavailable, Status: 503}}}, llm.CodeUnavailable},
		{"empty answer", &LLM{Chatter: &stubChatter{resp: llm.ChatResponse{Text: "  "}}}, llm.CodeUnavailable},
		{"budget spent", &LLM{Chatter: &stubChatter{}, Budget: stubBudget{}, DailyTokens: 1}, llm.CodeBudgetExhausted},
		{"budget unknown", &LLM{Chatter: &stubChatter{}, Budget: stubBudget{err: errors.New("down")}, DailyTokens: 1}, DegradedBudgetStore},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := tc.llm.Summarize(context.Background(), domain.Scope{}, sessionEvents(), 200)
			if len(out.Degraded) != 1 || out.Degraded[0] != tc.want {
				t.Fatalf("degraded = %v, want [%s]", out.Degraded, tc.want)
			}
			if out.Model != "heuristic" || out.Text == "" {
				t.Fatalf("fallback = %+v, want a heuristic summary", out)
			}
			for _, code := range out.Degraded {
				if code == llm.CodeNoEmbedding || code == llm.CodeTimeout {
					t.Fatalf("summary reported an embedding code %q", code)
				}
			}
		})
	}
}

func TestLLMSummarizerUsesTheModel(t *testing.T) {
	chat := &stubChatter{resp: llm.ChatResponse{Text: "- hub uses PostgreSQL 16 + pgvector"}}
	out := (&LLM{Chatter: chat, PromptVersion: "summary-v1"}).Summarize(context.Background(), domain.Scope{}, sessionEvents(), 200)
	if len(out.Degraded) != 0 || out.Model != "stub-chat" || !strings.Contains(out.Text, "pgvector") {
		t.Fatalf("summary = %+v", out)
	}
	if out.PromptVersion != "summary-v1" {
		t.Fatalf("prompt version = %q, want summary-v1", out.PromptVersion)
	}
}

// The summarizer must not write the provider error (which can echo a request
// or a key fragment) to the log.
func TestLLMSummarizerDoesNotLogProviderErrors(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(prev)

	secret := "sk-live-should-never-be-logged"
	chat := &stubChatter{err: &llm.Error{Code: llm.CodeUnauthorized, Status: 401, Message: "bad key " + secret}}
	_ = (&LLM{Chatter: chat}).Summarize(context.Background(), domain.Scope{}, sessionEvents(), 200)
	if strings.Contains(buf.String(), secret) {
		t.Fatalf("log contains the provider error: %s", buf.String())
	}
}

func TestForPolicyHonoursTheProfileName(t *testing.T) {
	configured := &LLM{Chatter: &stubChatter{}}
	withProfile := func(name string) policy.Policy {
		p := policy.Default()
		p.Models = &policy.Models{Summary: &policy.SummaryModel{Profile: name}}
		return p
	}
	cases := []struct {
		name       string
		configured Summarizer
		pol        policy.Policy
		wantLLM    bool
		wantCode   string
	}{
		{"default policy", configured, policy.Default(), true, ""},
		{"explicit summary", configured, withProfile("summary"), true, ""},
		{"opt out", configured, withProfile("none"), false, ""},
		{"unknown profile", configured, withProfile("gpt-big"), false, llm.CodeNoSummaryModel},
		{"nothing configured", nil, withProfile("summary"), false, llm.CodeNoSummaryModel},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, code := ForPolicy(tc.configured, tc.pol)
			_, isLLM := got.(*LLM)
			if isLLM != tc.wantLLM || code != tc.wantCode {
				t.Fatalf("ForPolicy = %T, %q; want llm=%t code=%q", got, code, tc.wantLLM, tc.wantCode)
			}
		})
	}
}

func TestALongSessionKeepsItsEnd(t *testing.T) {
	var events []event.Event
	for i := range 60 {
		text := fmt.Sprintf("step-%02d %s", i, strings.Repeat("filler ", 12))
		events = append(events, event.Event{Kind: event.KindTurn, Role: event.RoleUser, Content: &text})
	}
	heuristic, _ := Summarize(events, 300)
	model, _ := transcript(events, 300)
	for name, got := range map[string]string{"heuristic": heuristic, "transcript": model} {
		if !strings.Contains(got, "step-59") || strings.Contains(got, "step-00") {
			t.Errorf("%s does not keep the end:\n%s", name, got)
		}
		if strings.Index(got, "step-58") > strings.Index(got, "step-59") {
			t.Errorf("%s is not in order", name)
		}
	}
}

func TestForPolicySetsTheTenantsBudget(t *testing.T) {
	limit := int64(500)
	p := policy.Default()
	p.Models = &policy.Models{Summary: &policy.SummaryModel{BudgetTokensPerDay: &limit}}
	configured := &LLM{Chatter: &stubChatter{}}
	got, _ := ForPolicy(configured, p)
	if got.(*LLM).DailyTokens != limit || configured.DailyTokens != 0 {
		t.Fatalf("limits = %d, %d", got.(*LLM).DailyTokens, configured.DailyTokens)
	}
}
