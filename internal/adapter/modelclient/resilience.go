package modelclient

import (
	"context"
	"errors"
	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"math/rand/v2"
	"net/http"
	"sync"
	"time"
)

// Bounds for the resilience knobs. A profile can tune them, never past these
// limits: the worker must not hammer a sick provider, and a hung provider
// must not pin a goroutine for minutes.
const (
	MaxRetriesLimit        = config.MaxModelRetries
	DefaultRetryBackoff    = 200 * time.Millisecond
	maxRetryBackoff        = 5 * time.Second
	DefaultCircuitFailures = 5
	DefaultCircuitCooldown = 30 * time.Second
	maxCircuitCooldown     = 10 * time.Minute
)

// errCircuitOpen is not a separate degrade code: an open circuit reports
// model_unavailable, the same as the failures that opened it.
var errCircuitOpen = errors.New("circuit open after repeated provider failures")

// retryable reports whether another attempt can succeed: network failures,
// provider timeouts, 429 and 5xx. Client errors, bad credentials, malformed
// responses and width mismatches fail the same way every time.
func retryable(err error) bool {
	var e *llm.Error
	if !errors.As(err, &e) {
		return false
	}
	switch e.Code {
	case llm.CodeTimeout:
		return true
	case llm.CodeUnavailable:
		if e.Status == 0 {
			// Transport failure (connection refused, reset) rather than a
			// decode or shape problem, which never carries an Err from the
			// network layer.
			return e.Err != nil && !errors.Is(e.Err, errPermanent)
		}
		return e.Status == http.StatusTooManyRequests || e.Status >= 500
	default:
		return false
	}
}

// errPermanent marks request-building and response-shape failures, which fail
// the same way on every attempt, so retry logic can tell them from transport
// failures.
var errPermanent = errors.New("not retryable")

// backoff returns the wait before attempt n (1-based): exponential from base,
// capped, with up to 50% jitter so a fleet of workers does not retry in step.
func backoff(base time.Duration, n int) time.Duration {
	if base <= 0 {
		base = DefaultRetryBackoff
	}
	d := base << (n - 1)
	if d <= 0 || d > maxRetryBackoff {
		d = maxRetryBackoff
	}
	return d/2 + time.Duration(rand.Int64N(int64(d/2)+1))
}

// breaker is a consecutive-failure circuit breaker. While open, calls fail
// fast; after the cooldown one trial call is let through (half-open) and its
// outcome closes or reopens the circuit.
type breaker struct {
	threshold int
	cooldown  time.Duration
	now       func() time.Time

	mu        sync.Mutex
	failures  int
	openUntil time.Time
	trial     bool
}

func newBreaker(threshold int, cooldown time.Duration) *breaker {
	if threshold < 0 {
		return nil // disabled
	}
	if threshold == 0 {
		threshold = DefaultCircuitFailures
	}
	if cooldown <= 0 {
		cooldown = DefaultCircuitCooldown
	}
	if cooldown > maxCircuitCooldown {
		cooldown = maxCircuitCooldown
	}
	return &breaker{threshold: threshold, cooldown: cooldown, now: time.Now}
}

// allow reports whether a call may proceed.
func (b *breaker) allow() bool {
	if b == nil {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.failures < b.threshold {
		return true
	}
	if b.now().Before(b.openUntil) || b.trial {
		return false
	}
	b.trial = true
	return true
}

// record updates the circuit with one call outcome. Failures caused by the
// caller's own deadline or cancellation are not the provider's fault and are
// not counted.
func (b *breaker) record(ctx context.Context, err error) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.trial = false
	switch {
	case err == nil:
		b.failures = 0
	case ctx.Err() != nil:
		// caller gave up; says nothing about provider health
	case retryable(err):
		b.failures++
		if b.failures >= b.threshold {
			b.openUntil = b.now().Add(b.cooldown)
		}
	default:
		// a 4xx or a shape error is a configuration problem, not an outage
		b.failures = 0
	}
}

// call runs fn under the breaker with up to retries extra attempts.
func (c *Client) call(ctx context.Context, retries int, fn func(context.Context) error) error {
	if !c.breaker.allow() {
		return &llm.Error{Code: llm.CodeUnavailable, Message: "model provider unavailable", Err: errCircuitOpen}
	}
	var err error
	for attempt := 0; ; attempt++ {
		err = fn(ctx)
		if err == nil || attempt >= retries || !retryable(err) || ctx.Err() != nil {
			break
		}
		wait := backoff(c.settings.RetryBackoff, attempt+1)
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			c.breaker.record(ctx, err)
			return err
		case <-t.C:
		}
	}
	c.breaker.record(ctx, err)
	return err
}

// clampRetries keeps a profile's retry count inside [0, MaxRetriesLimit].
func clampRetries(n int) int {
	switch {
	case n < 0:
		return 0
	case n > MaxRetriesLimit:
		return MaxRetriesLimit
	default:
		return n
	}
}
