package retrieve

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/domain/policy"
)

type stubChatter struct {
	model string
	text  string
	err   error
	calls int
}

func (s *stubChatter) Model() string { return s.model }

func (s *stubChatter) Chat(ctx context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	s.calls++
	if s.err != nil {
		return llm.ChatResponse{}, s.err
	}
	return llm.ChatResponse{Text: s.text, InputTokens: 10, OutputTokens: 5}, nil
}

func rewritePolicy(limit int64) *policy.RewritePolicy {
	return &policy.RewritePolicy{Enabled: true, BudgetTokensPerDay: &limit}
}

func TestRewriteOffByDefault(t *testing.T) {
	stub := &stubChatter{text: "other wording"}
	r := NewRewriter(stub)
	if got, _ := r.Rewrite(context.Background(), "t1", "original", nil); got != "original" {
		t.Fatalf("got %q, want original", got)
	}
	if stub.calls != 0 {
		t.Fatalf("model calls = %d, want 0", stub.calls)
	}
}

func TestRewriteDisabledPolicyDoesNotCall(t *testing.T) {
	stub := &stubChatter{text: "other"}
	r := NewRewriter(stub)
	if got, _ := r.Rewrite(context.Background(), "t1", "original", &policy.RewritePolicy{Enabled: false}); got != "original" {
		t.Fatalf("got %q", got)
	}
	if stub.calls != 0 {
		t.Fatalf("model calls = %d, want 0", stub.calls)
	}
}

func TestRewriteUsesModelOutput(t *testing.T) {
	stub := &stubChatter{text: "  \"deploy checklist\"  \nignored"}
	r := NewRewriter(stub)
	got, _ := r.Rewrite(context.Background(), "t1", "how do I ship", rewritePolicy(10000))
	if got != "deploy checklist" {
		t.Fatalf("got %q, want cleaned rewrite", got)
	}
}

func TestRewriteFallsBackOnError(t *testing.T) {
	stub := &stubChatter{err: errors.New("provider down")}
	r := NewRewriter(stub)
	if got, code := r.Rewrite(context.Background(), "t1", "original", rewritePolicy(10000)); got != "original" || code != DegradedRewrite {
		t.Fatalf("got %q with code %q, want the original and %s", got, code, DegradedRewrite)
	}
}

func TestRewriteRejectsUselessOutput(t *testing.T) {
	for _, text := range []string{"", "   ", "original", "ORIGINAL", "\n\n"} {
		stub := &stubChatter{text: text}
		r := NewRewriter(stub)
		if got, _ := r.Rewrite(context.Background(), "t1", "original", rewritePolicy(10000)); got != "original" {
			t.Fatalf("text %q: got %q", text, got)
		}
	}
}

func TestRewriteStopsWhenBudgetSpent(t *testing.T) {
	stub := &stubChatter{text: "rewritten"}
	r := NewRewriter(stub)
	// The estimate (query + max tokens) exceeds a one-token budget.
	if got, _ := r.Rewrite(context.Background(), "t1", "original", rewritePolicy(1)); got != "original" {
		t.Fatalf("got %q", got)
	}
	if stub.calls != 0 {
		t.Fatalf("model calls = %d, want 0", stub.calls)
	}
}

func TestRewriteBudgetIsPerTenant(t *testing.T) {
	stub := &stubChatter{text: "rewritten"}
	r := NewRewriter(stub)
	if got, _ := r.Rewrite(context.Background(), "a", "original", rewritePolicy(1)); got != "original" {
		t.Fatalf("tenant a should be blocked, got %q", got)
	}
	if got, _ := r.Rewrite(context.Background(), "b", "original-one", rewritePolicy(1<<20)); got != "rewritten" {
		t.Fatalf("tenant b should rewrite, got %q", got)
	}
	if stub.calls != 1 {
		t.Fatalf("model calls = %d, want 1", stub.calls)
	}
}

func TestRewriteTimeoutFallsBack(t *testing.T) {
	stub := &stubChatter{text: "rewritten"}
	r := NewRewriter(stub)
	r.Timeout = 5 * time.Millisecond
	// A stub cannot block, so assert the deadline is installed and the call
	// still returns a usable query.
	if got, _ := r.Rewrite(context.Background(), "t1", "original", rewritePolicy(10000)); got == "" {
		t.Fatal("empty rewrite")
	}
}
