package onemem

import (
	"context"
	"errors"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// RetryPolicy bounds how the client resends a request that failed for a
// transient reason: no answer, 502/503/504, or 429. Every operation the client
// exposes is safe to resend: events are deduplicated by event_id and retained
// messages by the id each one gets before the first attempt, recall, profile,
// habits and job reads only read, a repeated feedback replaces itself, and forget
// and compact carry an Idempotency-Key that stays the same across the retries of
// one call.
type RetryPolicy struct {
	// MaxAttempts is the total number of attempts, the first one included.
	// Zero means DefaultMaxAttempts; 1 disables retries.
	MaxAttempts int
	// BaseDelay is the first backoff; it doubles per attempt with jitter.
	// Zero means DefaultBaseDelay.
	BaseDelay time.Duration
	// MaxDelay caps one backoff and the Retry-After the client will honour. A
	// 429 asking for longer than this is returned instead of waited out.
	// Zero means DefaultMaxDelay.
	MaxDelay time.Duration
}

// Retry defaults.
const (
	DefaultMaxAttempts = 3
	DefaultBaseDelay   = 200 * time.Millisecond
	DefaultMaxDelay    = 5 * time.Second
)

// NoRetry sends every request exactly once.
var NoRetry = RetryPolicy{MaxAttempts: 1}

func (p RetryPolicy) normalized() RetryPolicy {
	if p.MaxAttempts <= 0 {
		p.MaxAttempts = DefaultMaxAttempts
	}
	if p.BaseDelay <= 0 {
		p.BaseDelay = DefaultBaseDelay
	}
	if p.MaxDelay <= 0 {
		p.MaxDelay = DefaultMaxDelay
	}
	if p.BaseDelay > p.MaxDelay {
		p.BaseDelay = p.MaxDelay
	}
	return p
}

// delay returns how long to wait before attempt+1, and false when err must not
// be retried at all.
func (p RetryPolicy) delay(attempt int, err error) (time.Duration, bool) {
	var apiErr *APIError
	if !errors.As(err, &apiErr) || !IsRetryable(apiErr) {
		return 0, false
	}
	if apiErr.Status == http.StatusTooManyRequests && apiErr.RetryAfter > 0 {
		if apiErr.RetryAfter > p.MaxDelay {
			return 0, false
		}
		return apiErr.RetryAfter, true
	}
	backoff := p.BaseDelay << attempt
	if backoff <= 0 || backoff > p.MaxDelay {
		backoff = p.MaxDelay
	}
	// Full jitter in [backoff/2, backoff] keeps concurrent clients apart.
	half := backoff / 2
	return half + time.Duration(rand.Int64N(int64(half)+1)), true
}

// sleep waits d or until ctx ends.
func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// parseRetryAfter reads a Retry-After header in seconds or as an HTTP date.
func parseRetryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil {
		if secs < 0 {
			return 0
		}
		return time.Duration(secs) * time.Second
	}
	if at, err := http.ParseTime(v); err == nil {
		if d := time.Until(at); d > 0 {
			return d
		}
	}
	return 0
}
