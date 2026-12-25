package consolidate

import (
	"context"
	"errors"
	"testing"

	"github.com/huu-quyet/onemem/internal/adapter/cache"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/usecase/extract"
)

// TestWorkerReusesCachedExtraction pins the C4 contract: the same window text,
// model and prompt version is extracted once, and a fact written by an earlier
// run advances the hot epoch so the next read misses.
func TestWorkerReusesCachedExtraction(t *testing.T) {
	st := openStore(t)
	scope := workerScope()
	session := seed(t, st, scope)
	ctx := context.Background()
	job := domain.Job{Trigger: "manual", SessionID: session}

	c4 := cache.NewExtractionCache(cache.NewLRU(0))
	review := New(st, extract.New(extract.Config{}), Config{
		Owner: "test", Batch: 4, Rules: Rules{}, Cache: c4,
	})
	first, err := review.Extract(ctx, scope, job)
	if err != nil {
		t.Fatalf("first extract: %v", err)
	}
	if first.Cached != 0 {
		t.Fatalf("first run cached = %d, want 0", first.Cached)
	}
	second, err := review.Extract(ctx, scope, job)
	if err != nil {
		t.Fatalf("second extract: %v", err)
	}
	if second.Cached != 1 {
		t.Fatalf("second run cached = %d, want 1", second.Cached)
	}
	if second.Candidates != first.Candidates {
		t.Fatalf("cached candidates = %d, want %d", second.Candidates, first.Candidates)
	}

	// Auto-accept writes a fact, which advances the hot epoch: the entry that
	// was compared against the older fact set must not be reused.
	auto := New(st, extract.New(extract.Config{}), Config{
		Owner: "test", Batch: 4, Rules: Rules{AutoAccept: true, MinConfidence: 0.5}, Cache: c4,
	})
	accepted, err := auto.Extract(ctx, scope, job)
	if err != nil {
		t.Fatalf("auto extract: %v", err)
	}
	if accepted.Accepted == 0 {
		t.Fatal("auto run accepted nothing")
	}
	after, err := auto.Extract(ctx, scope, job)
	if err != nil {
		t.Fatalf("extract after accept: %v", err)
	}
	if after.Cached != 0 {
		t.Fatalf("cached = %d after the epoch moved, want 0", after.Cached)
	}
}

type outageChatter struct {
	down  bool
	calls int
}

func (c *outageChatter) Model() string { return "m" }
func (c *outageChatter) Chat(context.Context, llm.ChatRequest) (llm.ChatResponse, error) {
	c.calls++
	if c.down {
		return llm.ChatResponse{}, &llm.Error{Code: llm.CodeUnavailable, Message: "down", Err: errors.New("refused")}
	}
	return llm.ChatResponse{Text: `{"candidates":[]}`}, nil
}

func TestDegradedExtractionIsNotCached(t *testing.T) {
	st := openStore(t)
	chat := &outageChatter{down: true}
	w := New(st, extract.New(extract.Config{Chatter: chat}), Config{Owner: "t", Batch: 4, Cache: cache.NewExtractionCache(cache.NewLRU(0))})
	session, stats := say(t, st, w, "", "We agreed the billing exporter ships every Tuesday evening")
	if chat.calls == 0 || len(stats.Degraded) == 0 {
		t.Fatalf("the model tier did not run: %+v", stats)
	}
	chat.down, chat.calls = false, 0
	if stats := extractAgain(t, w, session); chat.calls == 0 || stats.Cached != 0 || len(stats.Degraded) != 0 {
		t.Fatalf("calls = %d, stats = %+v", chat.calls, stats)
	}
}
