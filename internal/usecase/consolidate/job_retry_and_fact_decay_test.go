package consolidate

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
)

func TestRetryDelayDoublesAndCaps(t *testing.T) {
	base, max := 30*time.Second, 10*time.Minute
	cases := map[int]time.Duration{
		0: 30 * time.Second, 1: 30 * time.Second, 2: time.Minute, 3: 2 * time.Minute,
		4: 4 * time.Minute, 5: 8 * time.Minute, 6: 10 * time.Minute, 60: 10 * time.Minute,
	}
	for attempt, want := range cases {
		if got := RetryDelay(base, max, attempt); got != want {
			t.Errorf("RetryDelay(attempt=%d) = %v, want %v", attempt, got, want)
		}
	}
}

func TestRetryAtHonoursCapAndPermanentFailures(t *testing.T) {
	w := New(nil, nil, Config{})
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	transient := errors.New("model timeout")

	at, ok := w.retryAt(domain.Job{Attempts: 1}, transient, now)
	if !ok || !at.Equal(now.Add(DefaultRetryBase)) {
		t.Fatalf("first failure: retry=%v at=%v, want retry at %v", ok, at, now.Add(DefaultRetryBase))
	}
	if _, ok := w.retryAt(domain.Job{Attempts: domain.MaxJobAttempts}, transient, now); ok {
		t.Fatal("a job that used every attempt must fail, not retry")
	}
	permanent := fmt.Errorf("%w: job has no session", errPermanent)
	if _, ok := w.retryAt(domain.Job{Attempts: 1}, permanent, now); ok {
		t.Fatal("a permanent failure must not retry")
	}
}
