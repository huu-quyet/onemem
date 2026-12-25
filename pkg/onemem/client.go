package onemem

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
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
	user    string
	groups  string // of user, separated by spaces
	userErr error  // a malformed user id; every call returns it
	timeout time.Duration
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
			c.timeout = d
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
		timeout: DefaultTimeout,
		retry:   RetryPolicy{}.normalized(),
	}
	for _, opt := range opts {
		opt(c)
	}
	if c.hc == nil {
		c.hc = &http.Client{Timeout: c.timeout}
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
	// With an id on every message, a retry cannot store it twice. A request with
	// both Content and Messages is left for the hub to refuse.
	if req.Content != "" && len(req.Messages) == 0 {
		req.Messages, req.Content = []Message{{Role: string(RoleUser), Content: req.Content}}, ""
	}
	req.Messages = slices.Clone(req.Messages)
	for i := range req.Messages {
		if req.Messages[i].ID == "" {
			req.Messages[i].ID = uuid.NewString()
		}
	}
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
		TurnID         string   `json:"turn_id,omitempty"`
		RunID          string   `json:"run_id,omitempty"`
	}{
		Query:          req.Query,
		Scope:          scope{AgentID: req.AgentID, SessionID: req.SessionID, ScopeKey: req.ScopeKey},
		BudgetTokens:   req.BudgetTokens,
		Kinds:          req.Kinds,
		Filters:        req.Filters,
		TopK:           req.TopK,
		IncludeContext: req.IncludeContext,
		TurnID:         req.TurnID,
		RunID:          req.RunID,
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
	ScopeKey  string `json:"scope_key,omitempty"`
}

// Forget hides the selected memories. Unlike the HTTP API it only previews the
// impact, for every selector, unless DryRun points to false.
func (c *Client) Forget(ctx context.Context, req ForgetRequest) (ForgetResult, error) {
	var out ForgetResult
	if req.DryRun == nil {
		req.DryRun = new(true)
	}
	headers := map[string]string{"Idempotency-Key": idempotencyKey(req.IdempotencyKey)}
	if err := c.do(ctx, http.MethodPost, "/v1/forget", req, &out, headers); err != nil {
		return ForgetResult{}, err
	}
	return out, nil
}

// Compact compacts one session into a summary or keeps only its tail. A hub that
// summarizes with a model answers before it is done: JobID is then set and
// [Client.CompactionJob] has the result.
func (c *Client) Compact(ctx context.Context, req CompactRequest) (CompactResult, error) {
	var out CompactResult
	headers := map[string]string{"Idempotency-Key": idempotencyKey(req.IdempotencyKey)}
	if err := c.do(ctx, http.MethodPost, "/v1/compact", req, &out, headers); err != nil {
		return CompactResult{}, err
	}
	return out, nil
}

// CompactionJob reads the state of a compaction that Compact left running. The hub
// keeps a finished job for some minutes; an unknown one is an error for which
// [IsNotFound] is true.
func (c *Client) CompactionJob(ctx context.Context, jobID string) (CompactionJob, error) {
	var out CompactionJob
	if err := c.do(ctx, http.MethodGet, "/v1/compact/jobs/"+url.PathEscape(jobID), nil, &out, nil); err != nil {
		return CompactionJob{}, err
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

// Explore returns the facts connected to the names in req.About, the nearest first.
func (c *Client) Explore(ctx context.Context, req ExploreRequest) ([]LinkedFact, error) {
	var out struct {
		Facts []LinkedFact `json:"facts"`
	}
	if err := c.do(ctx, http.MethodPost, "/v1/explore", req, &out, nil); err != nil {
		return nil, err
	}
	return out.Facts, nil
}

// Habits returns how many turns the calling user worked with each entity, most
// used first within each kind.
func (c *Client) Habits(ctx context.Context, q HabitQuery) ([]Habit, error) {
	params := url.Values{}
	for name, value := range map[string]string{"kind": q.Kind, "type": q.Type, "agent_id": q.AgentID, "scope_key": q.ScopeKey} {
		if value != "" {
			params.Set(name, value)
		}
	}
	if !q.Since.IsZero() {
		params.Set("since", q.Since.UTC().Format(time.RFC3339Nano))
	}
	if q.MinCount > 0 {
		params.Set("min_count", strconv.Itoa(q.MinCount))
	}
	if q.Limit > 0 {
		params.Set("limit", strconv.Itoa(q.Limit))
	}
	path := "/v1/habits"
	if len(params) > 0 {
		path += "?" + params.Encode()
	}
	var out struct {
		Habits []Habit `json:"habits"`
	}
	if err := c.do(ctx, http.MethodGet, path, nil, &out, nil); err != nil {
		return nil, err
	}
	return out.Habits, nil
}

// Feedback stores a verdict on what a recall returned. A second verdict on the
// same item replaces the first.
func (c *Client) Feedback(ctx context.Context, req FeedbackRequest) error {
	return c.do(ctx, http.MethodPost, "/v1/feedback", req, &struct{}{}, nil)
}

// ForUser returns a client that acts for one user of the tenant, named by its
// external id and created on first use. It shares the connections of c. The token
// must belong to a service principal and carry the memory.delegate scope.
//
// groups are the groups the user belongs to, by your own ids, at most 32. They
// give access to the skills and procedures of those groups for the calls of this
// client. Take them from your own records, never from the user or a model.
//
// The id, like each group, is 1 to 200 printable ASCII characters without spaces. With any other id
// every call returns an [ErrInvalid] error and sends nothing, because a dropped or
// trimmed header would act for the service itself or for somebody else.
func (c *Client) ForUser(externalRef string, groups ...string) *Client {
	clone := *c
	clone.user, clone.groups, clone.userErr = externalRef, strings.Join(groups, " "), nil
	if !validRef(externalRef) {
		clone.userErr = &APIError{Status: http.StatusBadRequest, Code: "invalid_request",
			Message: "the user id must be 1 to 200 printable ASCII characters without spaces"}
	}
	for _, group := range groups {
		if !validRef(group) {
			clone.userErr = &APIError{Status: http.StatusBadRequest, Code: "invalid_request",
				Message: "a group must be 1 to 200 printable ASCII characters without spaces"}
		}
	}
	return &clone
}

func validRef(ref string) bool {
	return ref != "" && len(ref) <= 200 && !strings.ContainsFunc(ref, func(r rune) bool { return r <= ' ' || r > '~' })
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
	if c.userErr != nil {
		return c.userErr
	}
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
	if c.user != "" {
		req.Header.Set("X-OneMem-User", c.user)
	}
	if c.groups != "" {
		req.Header.Set("X-OneMem-Groups", c.groups)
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
