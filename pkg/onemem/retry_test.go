package onemem

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// flakyHub answers each request with the next scripted status, then 200.
type flakyHub struct {
	mu      sync.Mutex
	script  []int
	headers []http.Header
	retry   string
}

func (f *flakyHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.headers = append(f.headers, r.Header.Clone())
	status := http.StatusOK
	if len(f.script) > 0 {
		status, f.script = f.script[0], f.script[1:]
	}
	f.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	if status == http.StatusTooManyRequests && f.retry != "" {
		w.Header().Set("Retry-After", f.retry)
	}
	w.WriteHeader(status)
	if status != http.StatusOK {
		_, _ = w.Write([]byte(`{"error":{"code":"` + codeFor(status) + `","message":"scripted","request_id":"r"}}`))
		return
	}
	_, _ = w.Write([]byte(`{"receipt_id":"rcpt","tombstones":1,"facts_closed":0,"dry_run":false,"request_id":"ok"}`))
}

func (f *flakyHub) attempts() []http.Header {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]http.Header(nil), f.headers...)
}

func codeFor(status int) string {
	switch status {
	case http.StatusTooManyRequests:
		return "rate_limited"
	case http.StatusServiceUnavailable:
		return "unavailable"
	case http.StatusBadRequest:
		return "invalid_request"
	case http.StatusForbidden:
		return "insufficient_scope"
	}
	return "internal"
}

func fastRetry() RetryPolicy {
	return RetryPolicy{MaxAttempts: 3, BaseDelay: time.Millisecond, MaxDelay: 2 * time.Second}
}

func TestRetryRecoversFromUnavailableWithOneIdempotencyKey(t *testing.T) {
	hub := &flakyHub{script: []int{http.StatusServiceUnavailable, http.StatusBadGateway}}
	srv := httptest.NewServer(hub)
	defer srv.Close()

	c, _ := NewClient(srv.URL, "tok", WithRetry(fastRetry()))
	res, err := c.Forget(context.Background(), ForgetRequest{Selector: ForgetSelector{EventIDs: []string{"e1"}}})
	if err != nil {
		t.Fatalf("forget: %v", err)
	}
	if res.ReceiptID != "rcpt" {
		t.Fatalf("result = %+v", res)
	}
	seen := hub.attempts()
	if len(seen) != 3 {
		t.Fatalf("attempts = %d, want 3", len(seen))
	}
	key := seen[0].Get("Idempotency-Key")
	if key == "" {
		t.Fatal("forget sent no Idempotency-Key")
	}
	for i, h := range seen {
		if h.Get("Idempotency-Key") != key {
			t.Fatalf("attempt %d changed the Idempotency-Key: %q != %q", i, h.Get("Idempotency-Key"), key)
		}
	}
}

func TestRetryKeepsCallerIdempotencyKey(t *testing.T) {
	hub := &flakyHub{}
	srv := httptest.NewServer(hub)
	defer srv.Close()
	c, _ := NewClient(srv.URL, "tok")
	if _, err := c.Compact(context.Background(), CompactRequest{SessionID: "s", IdempotencyKey: "caller-key"}); err != nil {
		t.Fatalf("compact: %v", err)
	}
	if got := hub.attempts()[0].Get("Idempotency-Key"); got != "caller-key" {
		t.Fatalf("Idempotency-Key = %q", got)
	}
}

func TestRetryHonoursRetryAfter(t *testing.T) {
	hub := &flakyHub{script: []int{http.StatusTooManyRequests}, retry: "1"}
	srv := httptest.NewServer(hub)
	defer srv.Close()

	c, _ := NewClient(srv.URL, "tok", WithRetry(fastRetry()))
	start := time.Now()
	if _, err := c.Forget(context.Background(), ForgetRequest{Selector: ForgetSelector{EventIDs: []string{"e1"}}}); err != nil {
		t.Fatalf("forget: %v", err)
	}
	if d := time.Since(start); d < 900*time.Millisecond {
		t.Fatalf("retried after %s, Retry-After asked for 1s", d)
	}
	if n := len(hub.attempts()); n != 2 {
		t.Fatalf("attempts = %d, want 2", n)
	}
}

func TestRetryGivesUpWhenRetryAfterExceedsMaxDelay(t *testing.T) {
	hub := &flakyHub{script: []int{http.StatusTooManyRequests}, retry: "60"}
	srv := httptest.NewServer(hub)
	defer srv.Close()

	c, _ := NewClient(srv.URL, "tok", WithRetry(fastRetry()))
	_, err := c.Recall(context.Background(), RecallRequest{Query: "x"})
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("err = %v, want rate limited", err)
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.RetryAfter != time.Minute {
		t.Fatalf("RetryAfter not surfaced: %+v", err)
	}
	if n := len(hub.attempts()); n != 1 {
		t.Fatalf("attempts = %d, want 1", n)
	}
}

func TestRetrySkipsPermanentErrors(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusForbidden, http.StatusInternalServerError} {
		hub := &flakyHub{script: []int{status}}
		srv := httptest.NewServer(hub)
		c, _ := NewClient(srv.URL, "tok", WithRetry(fastRetry()))
		_, err := c.Recall(context.Background(), RecallRequest{Query: "x"})
		srv.Close()
		if err == nil {
			t.Fatalf("status %d: expected an error", status)
		}
		if n := len(hub.attempts()); n != 1 {
			t.Fatalf("status %d: attempts = %d, want 1", status, n)
		}
	}
}

func TestRetryStopsWhenContextEnds(t *testing.T) {
	hub := &flakyHub{script: []int{503, 503, 503, 503}}
	srv := httptest.NewServer(hub)
	defer srv.Close()
	c, _ := NewClient(srv.URL, "tok", WithRetry(RetryPolicy{MaxAttempts: 4, BaseDelay: time.Second, MaxDelay: time.Second}))
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := c.Recall(ctx, RecallRequest{Query: "x"})
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v, want the last hub answer", err)
	}
	if d := time.Since(start); d > 900*time.Millisecond {
		t.Fatalf("waited %s after the context ended", d)
	}
}

func TestErrorClasses(t *testing.T) {
	cases := []struct {
		err  *APIError
		want error
	}{
		{&APIError{Status: 401, Code: "unauthenticated"}, ErrUnauthorized},
		{&APIError{Status: 403, Code: "insufficient_scope"}, ErrForbidden},
		{&APIError{Status: 403, Code: "tenant_mismatch"}, ErrForbidden},
		{&APIError{Status: 404, Code: "profile_not_found"}, ErrNotFound},
		{&APIError{Status: 409, Code: "seq_conflict"}, ErrConflict},
		{&APIError{Status: 422, Code: "invalid_field"}, ErrInvalid},
		{&APIError{Status: 413, Code: "payload_too_large"}, ErrInvalid},
		{&APIError{Status: 429, Code: "rate_limited"}, ErrRateLimited},
		{&APIError{Status: 503, Code: "unavailable"}, ErrUnavailable},
		{&APIError{Code: codeUnreachable}, ErrUnavailable},
	}
	all := []error{ErrUnauthorized, ErrForbidden, ErrNotFound, ErrConflict, ErrInvalid, ErrRateLimited, ErrUnavailable}
	for _, tc := range cases {
		for _, sentinel := range all {
			got := errors.Is(tc.err, sentinel)
			if got != (sentinel == tc.want) {
				t.Errorf("%d %s: errors.Is(%v) = %v", tc.err.Status, tc.err.Code, sentinel, got)
			}
		}
	}
	if IsRetryable(&APIError{Status: 500, Code: "internal"}) {
		t.Error("500 must not be retryable")
	}
}

func TestParseRetryAfter(t *testing.T) {
	if d := parseRetryAfter("3"); d != 3*time.Second {
		t.Fatalf("seconds: %s", d)
	}
	if d := parseRetryAfter(time.Now().Add(10 * time.Second).UTC().Format(http.TimeFormat)); d <= 0 || d > 11*time.Second {
		t.Fatalf("http date: %s", d)
	}
	for _, v := range []string{"", "-1", "soon"} {
		if d := parseRetryAfter(v); d != 0 {
			t.Fatalf("%q: %s", v, d)
		}
	}
}
