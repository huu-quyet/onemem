package e2e

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

func newLimitedHarness(t *testing.T, cfg config.Config) *harness {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	path := testpg.DSN(t)
	st, err := postgres.Open(ctx, path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	a, err := auth.Embedded(ctx, st, "local", "local")
	if err != nil {
		t.Fatalf("embedded auth: %v", err)
	}
	cfg.AuthMode = config.ModeEmbedded
	cfg.DBURL = path
	cfg.DataDir = dir
	return newHarness(t, cfg, st, a, "")
}

func getSessions(t *testing.T, h *harness) (int, http.Header, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, h.srv.URL+"/v1/sessions?agent_id=claude-code&host_session_id=e2e", nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	res, err := h.srv.Client().Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, res.Header, body
}

func TestRateLimitPerUser(t *testing.T) {
	h := newLimitedHarness(t, config.Config{
		RateLimitEnabled:   true,
		RateLimitIPRPS:     1000,
		RateLimitIPBurst:   1000,
		RateLimitUserRPS:   1,
		RateLimitUserBurst: 1,
	})
	if status, _, _ := getSessions(t, h); status != http.StatusOK {
		t.Fatalf("first status = %d, want 200", status)
	}

	status, header, body := getSessions(t, h)
	if status != http.StatusTooManyRequests {
		t.Fatalf("second status = %d, want 429 (%s)", status, body)
	}
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if env.Error.Code != "rate_limited" {
		t.Fatalf("code = %q, want rate_limited", env.Error.Code)
	}
	if header.Get("Retry-After") == "" {
		t.Fatal("missing Retry-After")
	}
}

func TestRateLimitPerIP(t *testing.T) {
	h := newLimitedHarness(t, config.Config{
		RateLimitEnabled:   true,
		RateLimitIPRPS:     1,
		RateLimitIPBurst:   1,
		RateLimitUserRPS:   1000,
		RateLimitUserBurst: 1000,
	})
	if status, _, _ := getSessions(t, h); status != http.StatusOK {
		t.Fatalf("first status = %d, want 200", status)
	}
	if status, _, _ := getSessions(t, h); status != http.StatusTooManyRequests {
		t.Fatalf("second status = %d, want 429", status)
	}
}

func TestRateLimitDisabled(t *testing.T) {
	h := newLimitedHarness(t, config.Config{
		RateLimitEnabled:   false,
		RateLimitIPRPS:     1,
		RateLimitIPBurst:   1,
		RateLimitUserRPS:   1,
		RateLimitUserBurst: 1,
	})
	for i := 0; i < 3; i++ {
		if status, _, body := getSessions(t, h); status != http.StatusOK {
			t.Fatalf("request %d status = %d, want 200 (%s)", i, status, body)
		}
	}
}
