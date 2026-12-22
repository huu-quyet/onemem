package httpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/platform/config"
)

func TestRateLimiterBurstThenRefill(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l := newRateLimiter(func() time.Time { return now })

	for i := 0; i < 2; i++ {
		if ok, _ := l.take("k", 1, 2); !ok {
			t.Fatalf("request %d rejected inside burst", i)
		}
	}
	ok, wait := l.take("k", 1, 2)
	if ok {
		t.Fatal("third request passed a burst of two")
	}
	if wait != time.Second {
		t.Fatalf("wait = %v, want 1s", wait)
	}

	now = now.Add(500 * time.Millisecond)
	if ok, wait := l.take("k", 1, 2); ok || wait != 500*time.Millisecond {
		t.Fatalf("half refill: ok=%v wait=%v, want false/500ms", ok, wait)
	}

	now = now.Add(600 * time.Millisecond)
	if ok, _ := l.take("k", 1, 2); !ok {
		t.Fatal("request rejected after a full token refilled")
	}
}

func TestRateLimiterSeparatesKeys(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l := newRateLimiter(func() time.Time { return now })
	if ok, _ := l.take("a", 1, 1); !ok {
		t.Fatal("first key rejected")
	}
	if ok, _ := l.take("a", 1, 1); ok {
		t.Fatal("budget leaked within one key")
	}
	if ok, _ := l.take("b", 1, 1); !ok {
		t.Fatal("second key shared the first key's budget")
	}
}

func TestRateLimiterUnsetLimitAllows(t *testing.T) {
	l := newRateLimiter(time.Now)
	for i := 0; i < 10; i++ {
		if ok, _ := l.take("k", 0, 0); !ok {
			t.Fatal("unset limit rejected a request")
		}
	}
}

func TestRateLimiterRateChangeResetsBucket(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l := newRateLimiter(func() time.Time { return now })
	l.take("k", 1, 1)
	if ok, _ := l.take("k", 1, 1); ok {
		t.Fatal("budget not enforced")
	}
	if ok, _ := l.take("k", 5, 5); !ok {
		t.Fatal("new limit did not replace the stale bucket")
	}
}

type stubPolicies map[string][]byte

func (s stubPolicies) TenantPolicy(_ context.Context, tenantID string) ([]byte, bool, error) {
	raw, ok := s[tenantID]
	return raw, ok, nil
}

func TestUserLimitReadsPolicyOverride(t *testing.T) {
	tenantPolicy := policy.Default()
	wantRPS, wantBurst := 3.5, 7
	tenantPolicy.RateLimit = &policy.RateLimit{PerUserRPS: &wantRPS, PerUserBurst: &wantBurst}
	raw, err := json.Marshal(tenantPolicy)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{
		cfg:      config.Config{RateLimitUserRPS: 20, RateLimitUserBurst: 40},
		policies: policy.NewResolver(policy.Default(), "fallback", stubPolicies{"tenant": raw}, time.Minute),
	}
	req := httptest.NewRequest(http.MethodGet, "/v1/sessions", nil)

	rps, burst := s.userLimit(req, "tenant")
	if rps != 3.5 || burst != 7 {
		t.Fatalf("override = %v/%v, want 3.5/7", rps, burst)
	}

	rps, burst = s.userLimit(req, "other")
	if rps != 20 || burst != 40 {
		t.Fatalf("fallback = %v/%v, want 20/40", rps, burst)
	}
}

type fixedAuth struct{}

func (fixedAuth) Authenticate(context.Context, *http.Request) (auth.Principal, error) {
	return auth.Principal{TenantID: "t1", UserID: "u1", Scopes: []string{"memory.read"}}, nil
}

func TestHandlerRejectsSecondRequestWithRetryAfter(t *testing.T) {
	s := &Server{
		cfg: config.Config{
			RateLimitEnabled:   true,
			RateLimitIPRPS:     100,
			RateLimitIPBurst:   100,
			RateLimitUserRPS:   1,
			RateLimitUserBurst: 1,
		},
		policies:    policy.NewResolver(policy.Default(), "p0", nil, 0),
		auth:        fixedAuth{},
		ipLimiter:   newRateLimiter(time.Now),
		userLimiter: newRateLimiter(time.Now),
	}
	h := s.Handler()

	first := httptest.NewRecorder()
	h.ServeHTTP(first, httptest.NewRequest(http.MethodGet, "/v1/nothing", nil))
	if first.Code == http.StatusTooManyRequests {
		t.Fatal("first request was limited")
	}

	second := httptest.NewRecorder()
	h.ServeHTTP(second, httptest.NewRequest(http.MethodGet, "/v1/nothing", nil))
	if second.Code != http.StatusTooManyRequests {
		t.Fatalf("second status = %d, want 429", second.Code)
	}
	if got := second.Header().Get("Retry-After"); got != "1" {
		t.Fatalf("Retry-After = %q, want 1", got)
	}
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(second.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if env.Error.Code != "rate_limited" {
		t.Fatalf("code = %q, want rate_limited", env.Error.Code)
	}
}
