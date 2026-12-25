package consolidate

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/usecase/extract"
)

type unreliableChatter struct{ down bool }

func (c *unreliableChatter) Model() string { return "m" }
func (c *unreliableChatter) Chat(context.Context, llm.ChatRequest) (llm.ChatResponse, error) {
	if c.down {
		return llm.ChatResponse{}, errors.New("connection refused")
	}
	return llm.ChatResponse{Text: `{"candidates":[]}`}, nil
}

// A window the model never read must be read once the model is back. What the
// rules found in the meantime is kept.
func TestAModelOutageIsRetried(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	scope := workerScope()
	jobID := enqueue(t, st, scope, seed(t, st, scope))
	chat := &unreliableChatter{down: true}
	w := New(st, extract.New(extract.Config{Chatter: chat}), Config{RetryBase: time.Millisecond})

	if _, err := w.Step(ctx); err == nil {
		t.Fatal("the step hid the outage")
	}
	job, err := st.Job(ctx, scope, jobID)
	if err != nil || job.Status != "queued" || job.Error == "" {
		t.Fatalf("during the outage: %+v, %v, want the job queued with its error", job, err)
	}
	if len(pendingCount(t, st, scope, "pending")) == 0 {
		t.Fatal("the rules' findings were dropped")
	}

	chat.down = false
	time.Sleep(20 * time.Millisecond)
	if n, err := w.Step(ctx); err != nil || n != 1 {
		t.Fatalf("after the outage: %d, %v", n, err)
	}
	if job, err = st.Job(ctx, scope, jobID); err != nil || job.Status != "done" {
		t.Fatalf("after the outage: %+v, %v", job, err)
	}
}

func TestOnlyAnOutageIsWorthAnotherAttempt(t *testing.T) {
	retried := []string{llm.CodeUnavailable, llm.CodeTimeout, llm.CodeUnauthorized, extract.DegradedBudgetStore}
	for _, code := range append(slices.Clone(retried), llm.CodeBudgetExhausted, extract.DegradedOutputInvalid, extract.DegradedPrompt, DegradedDisabled) {
		if got := modelOutage([]string{code}) != nil; got != slices.Contains(retried, code) {
			t.Errorf("%s retried: %v", code, got)
		}
	}
}
