package onemem

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
)

// DefaultTimeout bounds one HTTP attempt. Recall may take longer than a health
// probe, so the default is generous.
const DefaultTimeout = 30 * time.Second

// maxResponse caps a decoded response body. Recall and export payloads are the
// large ones; everything else is far smaller.
const maxResponse = 16 << 20

// Client talks to one hub as one principal. It is safe for concurrent use.
type Client struct {
	baseURL string
	token   string
	hc      *http.Client
	retry   RetryPolicy
}

// Option tunes a Client.
type Option func(*Client)

// WithHTTPClient replaces the default HTTP client. It is the hook for proxies,
// tracing, or a custom TLS configuration.
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Client) {
		if hc != nil {
			c.hc = hc
		}
	}
}

// WithTimeout sets the per-attempt timeout of the default HTTP client. It is
// ignored when WithHTTPClient is also used.
func WithTimeout(d time.Duration) Option {
	return func(c *Client) {
		if d > 0 {
			c.hc.Timeout = d
		}
	}
}

// WithRetry replaces the retry policy. Use [NoRetry] to send every request once.
func WithRetry(p RetryPolicy) Option {
	return func(c *Client) { c.retry = p.normalized() }
}

// NewClient builds an HTTP client. The token is sent as a bearer credential; an
// empty token is allowed only for servers that do not require one.
func NewClient(baseURL, token string, opts ...Option) (*Client, error) {
	base, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return nil, fmt.Errorf("onemem: parse base URL: %w", err)
	}
	if base.Scheme != "http" && base.Scheme != "https" {
		return nil, fmt.Errorf("onemem: base URL must be http or https, got %q", baseURL)
	}
	if base.Host == "" {
		return nil, fmt.Errorf("onemem: base URL %q has no host", baseURL)
	}
	c := &Client{
		baseURL: strings.TrimSuffix(base.String(), "/"),
		token:   token,
		hc:      &http.Client{Timeout: DefaultTimeout},
		retry:   RetryPolicy{}.normalized(),
	}
	for _, opt := range opts {
		opt(c)
	}
	return c, nil
}

// Close releases idle connections.
func (c *Client) Close() error {
	if c.hc != nil {
		c.hc.CloseIdleConnections()
	}
	return nil
}

// Remember appends events. The hub assigns sequence numbers and returns a
// receipt; duplicate event IDs are reported, not rejected, which is what makes
// a retried batch safe.
func (c *Client) Remember(ctx context.Context, events []Event) (Receipt, error) {
	return c.remember(ctx, events, false)
}

// RememberReplay appends events that were captured from a host transcript
// rather than live. The hub skips the clock-skew check and marks them replayed.
func (c *Client) RememberReplay(ctx context.Context, events []Event) (Receipt, error) {
	return c.remember(ctx, events, true)
}

func (c *Client) remember(ctx context.Context, events []Event, replay bool) (Receipt, error) {
	var out Receipt
	if events == nil {
		events = []Event{}
	}
	body := struct {
		Events []Event `json:"events"`
	}{Events: events}
	headers := map[string]string{}
	if replay {
		headers["X-OneMem-Replay"] = "true"
	}
	if err := c.do(ctx, http.MethodPost, "/v1/events", body, &out, headers); err != nil {
		return Receipt{}, err
	}
	return out, nil
}

// Retain stores plain messages through POST /v1/memories. It is the simplest
// way to plug any agent, framework or harness in: no event envelope, no
// session bookkeeping. Facts are extracted from the messages in the background.
func (c *Client) Retain(ctx context.Context, req RetainRequest) (RetainReceipt, error) {
	var out RetainReceipt
	headers := map[string]string{}
	if req.Replay {
		headers["X-OneMem-Replay"] = "true"
	}
	if err := c.do(ctx, http.MethodPost, "/v1/memories", req, &out, headers); err != nil {
		return RetainReceipt{}, err
	}
	return out, nil
}

// Recall returns the memories relevant to the request, scoped to the token's
// tenant and user.
func (c *Client) Recall(ctx context.Context, req RecallRequest) (RecallResponse, error) {
	body := struct {
		Query          string   `json:"query"`
		Scope          scope    `json:"scope"`
		BudgetTokens   int      `json:"budget_tokens,omitempty"`
		Kinds          []string `json:"kinds,omitempty"`
		Filters        Filters  `json:"filters,omitempty"`
		TopK           int      `json:"top_k,omitempty"`
		IncludeContext bool     `json:"include_context,omitempty"`
	}{
		Query:          req.Query,
		Scope:          scope{AgentID: req.AgentID, SessionID: req.SessionID},
		BudgetTokens:   req.BudgetTokens,
		Kinds:          req.Kinds,
		Filters:        req.Filters,
		TopK:           req.TopK,
		IncludeContext: req.IncludeContext,
	}
	var out RecallResponse
	if err := c.do(ctx, http.MethodPost, "/v1/recall", body, &out, nil); err != nil {
		return RecallResponse{}, err
	}
	return out, nil
}

type scope struct {
	AgentID   string `json:"agent_id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
}

// Forget hides the selected memories. A dry run reports the impact without
// changing anything; pass DryRun:false to apply it.
func (c *Client) Forget(ctx context.Context, req ForgetRequest) (ForgetResult, error) {
	var out ForgetResult
	headers := map[string]string{"Idempotency-Key": idempotencyKey(req.IdempotencyKey)}
	if err := c.do(ctx, http.MethodPost, "/v1/forget", req, &out, headers); err != nil {
		return ForgetResult{}, err
	}
	return out, nil
}

// Compact compacts one session into a summary or keeps only its tail.
func (c *Client) Compact(ctx context.Context, req CompactRequest) (CompactResult, error) {
	var out CompactResult
	headers := map[string]string{"Idempotency-Key": idempotencyKey(req.IdempotencyKey)}
	if err := c.do(ctx, http.MethodPost, "/v1/compact", req, &out, headers); err != nil {
		return CompactResult{}, err
	}
	return out, nil
}

// Profile returns the active profile of the calling user for agentID. An empty
// agentID lets the hub use the agent bound to the credential. A missing
// profile is an error for which [IsNotFound] is true.
func (c *Client) Profile(ctx context.Context, agentID string) (Profile, error) {
	path := "/v1/profile"
	if agentID != "" {
		path += "?agent_id=" + url.QueryEscape(agentID)
	}
	var out struct {
		Profile   Profile `json:"profile"`
		RequestID string  `json:"request_id"`
	}
	if err := c.do(ctx, http.MethodGet, path, nil, &out, nil); err != nil {
		return Profile{}, err
	}
	out.Profile.RequestID = out.RequestID
	return out.Profile, nil
}

// idempotencyKey keeps a caller's key, or mints one for this call.
func idempotencyKey(key string) string {
	if key != "" {
		return key
	}
	return uuid.NewString()
}

// do sends one JSON request, retrying transient failures within the policy, and
// decodes one JSON response.
func (c *Client) do(ctx context.Context, method, path string, body, out any, headers map[string]string) error {
	var raw []byte
	if body != nil {
		var err error
		if raw, err = json.Marshal(body); err != nil {
			return fmt.Errorf("onemem: encode request: %w", err)
		}
	}
	policy := c.retry.normalized()
	for attempt := 0; ; attempt++ {
		err := c.once(ctx, method, path, raw, body != nil, out, headers)
		if err == nil {
			return nil
		}
		if attempt+1 >= policy.MaxAttempts {
			return err
		}
		wait, ok := policy.delay(attempt, err)
		if !ok {
			return err
		}
		if sleepErr := sleep(ctx, wait); sleepErr != nil {
			// The caller gave up while we waited; report the last hub answer,
			// which says more than "context canceled".
			return err
		}
	}
}

// once performs a single attempt.
func (c *Client) once(ctx context.Context, method, path string, raw []byte, hasBody bool, out any, headers map[string]string) error {
	var reader io.Reader
	if hasBody {
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return fmt.Errorf("onemem: build request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if hasBody {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := c.hc.Do(req)
	if err != nil {
		return &APIError{Code: codeUnreachable, Message: err.Error(), Err: err}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return &APIError{Status: resp.StatusCode, Code: "read_failed", Message: err.Error(), Err: err}
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return decodeError(resp.StatusCode, resp.Header, body)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return &APIError{Status: resp.StatusCode, Code: "decode_failed", Message: err.Error(), Err: err}
	}
	return nil
}
