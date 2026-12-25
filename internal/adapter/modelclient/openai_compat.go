package modelclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/huu-quyet/onemem/internal/domain/llm"
	"io"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Routes of the OpenAI wire format, relative to the base URL.
const (
	embedPath = "/embeddings"
	chatPath  = "/chat/completions"
)

// EmbedFormatBatch is the plain batch format of a self-hosted
// sentence-transformers service: {"texts"} in, {"embeddings"} out, in order.
const (
	EmbedFormatBatch = "batch"
	embedBatchPath   = "/embed-batch"
)

// Client is an OpenAI-compatible endpoint. It implements Embedder and Chatter;
// providers that disagree with the wire format belong behind the same
// interface, not inside callers.
type Client struct {
	settings Settings
	http     *http.Client
	breaker  *breaker
}

// New returns a client. A missing base URL is
// an error: a profile that cannot be called should fail at startup, not on the
// first recall.
func New(s Settings) (*Client, error) {
	if s.BaseURL == "" {
		return nil, errors.New("modelclient: base_url is required")
	}
	switch s.Capability {
	case "":
		s.Capability = llm.CapabilityEmbed
	case llm.CapabilityEmbed, llm.CapabilityChat:
	default:
		return nil, fmt.Errorf("modelclient: unknown capability %q", s.Capability)
	}
	if s.Timeout <= 0 {
		s.Timeout = 30 * time.Second
	}
	if s.MaxBatch <= 0 {
		s.MaxBatch = 32
	}
	if s.MaxInputTokens <= 0 {
		s.MaxInputTokens = 8192
	}
	if s.QueryTimeout <= 0 {
		s.QueryTimeout = llm.DefaultQueryTimeout
	}
	s.MaxRetries = clampRetries(s.MaxRetries)
	return &Client{
		settings: s,
		breaker:  newBreaker(s.CircuitFailures, s.CircuitCooldown),
		http: &http.Client{
			Timeout:       s.Timeout,
			CheckRedirect: refuseOtherHost,
			Transport: &http.Transport{
				Proxy:                 http.ProxyFromEnvironment,
				MaxIdleConnsPerHost:   4,
				ResponseHeaderTimeout: s.Timeout,
			},
		},
	}, nil
}

// Model is the configured model id.
func (c *Client) Model() string { return c.settings.Model }

// Dim is the expected embedding width; 0 means "whatever the server returns".
func (c *Client) Dim() int { return c.settings.Dim }

// Settings exposes the resolved settings for `models check` and doctor.
func (c *Client) Settings() Settings { return c.settings }

// QueryTimeout is the hot-path deadline for one query embedding.
func (c *Client) QueryTimeout() time.Duration { return c.settings.QueryTimeout }

// PrefixVersion fingerprints everything that turns a text into the exact
// provider input (prefixes and truncation), so a C5 key built from the raw
// text plus this version addresses the final input.
func (c *Client) PrefixVersion() string {
	sum := sha256.Sum256([]byte(c.settings.QueryPrefix + "\x00" + c.settings.DocumentPrefix + "\x00" +
		strconv.Itoa(c.settings.MaxInputTokens)))
	return hex.EncodeToString(sum[:4])
}

type embedRequest struct {
	Model          string   `json:"model"`
	Input          []string `json:"input"`
	Dimensions     int      `json:"dimensions,omitempty"`
	EncodingFormat string   `json:"encoding_format,omitempty"`
}

type embedResponse struct {
	Data []struct {
		Index     int       `json:"index"`
		Embedding []float32 `json:"embedding"`
	} `json:"data"`
	Usage struct {
		PromptTokens int `json:"prompt_tokens"`
	} `json:"usage"`
}

// Embed batches texts, applies the query/document prefix, truncates to the
// model's context, and returns unit vectors of exactly Dim floats. A query
// embedding is never retried: it runs on a caller deadline (the recall hot
// path uses QueryTimeout). Document batches retry transient failures up to
// MaxRetries.
func (c *Client) Embed(ctx context.Context, kind llm.Kind, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	retries := c.settings.MaxRetries
	if kind == llm.KindQuery {
		retries = 0
	}
	out := make([][]float32, 0, len(texts))
	for start := 0; start < len(texts); start += c.settings.MaxBatch {
		end := start + c.settings.MaxBatch
		if end > len(texts) {
			end = len(texts)
		}
		batch := make([]string, 0, end-start)
		for _, t := range texts[start:end] {
			batch = append(batch, c.prepare(kind, t))
		}
		var vecs [][]float32
		err := c.call(ctx, retries, func(ctx context.Context) error {
			var err error
			vecs, err = c.embedBatch(ctx, batch)
			return err
		})
		if err != nil {
			return nil, err
		}
		out = append(out, vecs...)
	}
	return out, nil
}

func (c *Client) prepare(kind llm.Kind, text string) string {
	prefix := c.settings.DocumentPrefix
	if kind == llm.KindQuery {
		prefix = c.settings.QueryPrefix
	}
	text = truncateRunes(strings.TrimSpace(text), c.settings.MaxInputTokens)
	if prefix == "" {
		return text
	}
	return prefix + text
}

// truncateRunes keeps at most maxInputTokens*4 runes. Real tokenizers differ by
// script; the margin is deliberately conservative because both embedding and
// chat endpoints fail the whole request when one input overflows.
func truncateRunes(s string, maxInputTokens int) string {
	limit := maxInputTokens * 4
	if len(s) <= limit {
		return s
	}
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return string(runes[:limit])
}

func (c *Client) embedBatch(ctx context.Context, batch []string) ([][]float32, error) {
	if c.settings.Format == EmbedFormatBatch {
		return c.embedPlainBatch(ctx, batch)
	}
	body := embedRequest{Model: c.settings.Model, Input: batch}
	if c.settings.Dim > 0 && c.settings.SendDimensions {
		body.Dimensions = c.settings.Dim
	}
	var resp embedResponse
	if err := c.post(ctx, c.route(embedPath), body, &resp); err != nil {
		return nil, err
	}
	if len(resp.Data) != len(batch) {
		return nil, &llm.Error{Code: llm.CodeUnavailable, Message: fmt.Sprintf("embedding response had %d vectors for %d inputs", len(resp.Data), len(batch))}
	}
	out := make([][]float32, len(batch))
	for _, d := range resp.Data {
		if d.Index < 0 || d.Index >= len(out) {
			return nil, &llm.Error{Code: llm.CodeUnavailable, Message: fmt.Sprintf("embedding index %d out of range", d.Index)}
		}
		if out[d.Index] != nil {
			// A repeated index would leave another input without a vector.
			return nil, &llm.Error{Code: llm.CodeUnavailable, Message: fmt.Sprintf("embedding index %d returned twice", d.Index)}
		}
		vec, err := c.fit(d.Embedding)
		if err != nil {
			return nil, err
		}
		out[d.Index] = vec
	}
	return out, nil
}

// embedPlainBatch speaks EmbedFormatBatch. The server names no model per
// request, so the configured name only identifies the vectors in the index.
func (c *Client) embedPlainBatch(ctx context.Context, batch []string) ([][]float32, error) {
	body := struct {
		Texts     []string `json:"texts"`
		Normalize bool     `json:"normalize"`
	}{batch, true}
	var resp struct {
		Embeddings [][]float32 `json:"embeddings"`
	}
	if err := c.post(ctx, c.route(embedBatchPath), body, &resp); err != nil {
		return nil, err
	}
	if len(resp.Embeddings) != len(batch) {
		return nil, &llm.Error{Code: llm.CodeUnavailable, Message: fmt.Sprintf("embedding response had %d vectors for %d inputs", len(resp.Embeddings), len(batch))}
	}
	out := make([][]float32, len(batch))
	for i, v := range resp.Embeddings {
		vec, err := c.fit(v)
		if err != nil {
			return nil, err
		}
		out[i] = vec
	}
	return out, nil
}

// route is the configured path, or def.
func (c *Client) route(def string) string {
	if c.settings.Path == "" {
		return def
	}
	return "/" + strings.TrimLeft(c.settings.Path, "/")
}

// fit cuts a vector to the width of the index and makes it a unit vector.
func (c *Client) fit(vec []float32) ([]float32, error) {
	if c.settings.Dim > 0 {
		if len(vec) < c.settings.Dim {
			return nil, &llm.Error{Code: llm.CodeDimMismatch, Message: fmt.Sprintf("model %s returned %d dimensions, index expects %d", c.settings.Model, len(vec), c.settings.Dim)}
		}
		vec = vec[:c.settings.Dim]
	}
	if len(vec) == 0 {
		return nil, &llm.Error{Code: llm.CodeUnavailable, Message: "empty embedding vector"}
	}
	return normalize(vec), nil
}

// normalize returns the unit-length vector; callers rely on cosine being a dot
// product, and truncation breaks unit length.
func normalize(v []float32) []float32 {
	var sum float64
	for _, f := range v {
		sum += float64(f) * float64(f)
	}
	if sum == 0 {
		return v
	}
	n := float32(math.Sqrt(sum))
	out := make([]float32, len(v))
	for i, f := range v {
		out[i] = f / n
	}
	return out
}

type chatRequest struct {
	Model          string         `json:"model"`
	Messages       []llm.Message  `json:"messages"`
	Temperature    *float64       `json:"temperature,omitempty"`
	TopP           *float64       `json:"top_p,omitempty"`
	MaxTokens      int            `json:"max_tokens,omitempty"`
	ResponseFormat map[string]any `json:"response_format,omitempty"`
	ExtraBody      map[string]any `json:"-"`
}

type chatResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
}

// Chat is the summarizer/extractor path. It strips a reasoning preamble so a
// model that ignores enable_thinking cannot leak it into a stored summary.
func (c *Client) Chat(ctx context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	body := chatRequest{
		Model:    c.settings.Model,
		Messages: req.Messages,
	}
	if req.Temperature != nil {
		body.Temperature = req.Temperature
	} else {
		body.Temperature = c.settings.Temperature
	}
	body.TopP = c.settings.TopP
	if c.settings.TopP != nil {
		body.TopP = c.settings.TopP
	}
	body.MaxTokens = req.MaxTokens
	if body.MaxTokens == 0 {
		body.MaxTokens = c.settings.MaxTokens
	}
	if req.JSON {
		body.ResponseFormat = map[string]any{"type": "json_object"}
	}
	var resp chatResponse
	err := c.call(ctx, c.settings.MaxRetries, func(ctx context.Context) error {
		resp = chatResponse{}
		return c.postExtra(ctx, chatPath, body, c.settings.ExtraBody, &resp)
	})
	if err != nil {
		return llm.ChatResponse{}, err
	}
	if len(resp.Choices) == 0 {
		return llm.ChatResponse{}, &llm.Error{Code: llm.CodeUnavailable, Message: "chat response had no choices"}
	}
	return llm.ChatResponse{
		Text:         StripThinking(resp.Choices[0].Message.Content),
		InputTokens:  resp.Usage.PromptTokens,
		OutputTokens: resp.Usage.CompletionTokens,
	}, nil
}

// StripThinking removes a leading or inline <think>…</think> block. Reasoning
// models emit it even when asked not to; summaries must not contain it.
func StripThinking(s string) string {
	for {
		start := strings.Index(s, "<think>")
		if start < 0 {
			break
		}
		end := strings.Index(s[start:], "</think>")
		if end < 0 {
			s = s[:start]
			break
		}
		s = s[:start] + s[start+end+len("</think>"):]
	}
	return strings.TrimSpace(s)
}

// Ping performs one cheap embedding round trip so `models check` can report
// reachability instead of guessing from configuration.
func (c *Client) Ping(ctx context.Context) error {
	_, err := c.embedBatch(ctx, []string{"ping"})
	return err
}

// PingChat performs one minimal chat completion against the chat endpoint, so
// a chat-only server is probed on the route it actually serves.
func (c *Client) PingChat(ctx context.Context) error {
	var resp chatResponse
	body := chatRequest{
		Model:     c.settings.Model,
		Messages:  []llm.Message{{Role: "user", Content: "ping"}},
		MaxTokens: 1,
	}
	if err := c.postExtra(ctx, chatPath, body, c.settings.ExtraBody, &resp); err != nil {
		return err
	}
	if len(resp.Choices) == 0 {
		return &llm.Error{Code: llm.CodeUnavailable, Message: "chat response had no choices"}
	}
	return nil
}

// Probe checks the endpoint that matches the profile's capability. Rerank
// profiles use a different wire client (modelclient.HTTPReranker) and are probed
// there.
func (c *Client) Probe(ctx context.Context) error {
	switch c.settings.Capability {
	case llm.CapabilityChat:
		return c.PingChat(ctx)
	case llm.CapabilityRerank:
		return fmt.Errorf("modelclient: rerank profiles are probed by the rerank client")
	default:
		return c.Ping(ctx)
	}
}

func (c *Client) post(ctx context.Context, path string, body any, out any) error {
	return c.postExtra(ctx, path, body, nil, out)
}

func (c *Client) postExtra(ctx context.Context, path string, body any, extra map[string]any, out any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return &llm.Error{Code: llm.CodeUnavailable, Message: "marshal request", Err: permanent(err)}
	}
	if len(extra) > 0 {
		var merged map[string]any
		if err := json.Unmarshal(payload, &merged); err != nil {
			return &llm.Error{Code: llm.CodeUnavailable, Message: "merge extra body", Err: permanent(err)}
		}
		for k, v := range extra {
			if _, exists := merged[k]; !exists {
				merged[k] = v
			}
		}
		payload, err = json.Marshal(merged)
		if err != nil {
			return &llm.Error{Code: llm.CodeUnavailable, Message: "marshal merged body", Err: permanent(err)}
		}
	}

	url := strings.TrimRight(c.settings.BaseURL, "/") + path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return &llm.Error{Code: llm.CodeUnavailable, Message: "build request", Err: permanent(err)}
	}
	setHeaders(req, c.settings.APIKey, c.settings.AuthHeader, c.settings.Headers)

	resp, err := c.http.Do(req)
	if err != nil {
		return classify(ctx, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return &llm.Error{Code: llm.CodeUnavailable, Message: "read response", Err: err}
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &llm.Error{
			Code:    codeForStatus(resp.StatusCode),
			Status:  resp.StatusCode,
			Message: fmt.Sprintf("%s returned %d: %s", url, resp.StatusCode, truncateRunes(string(raw), 200)),
		}
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return &llm.Error{Code: llm.CodeUnavailable, Message: "decode response", Err: permanent(err)}
	}
	return nil
}

// permanent tags err so the retry loop does not repeat a call that would fail
// identically.
func permanent(err error) error { return fmt.Errorf("%w: %w", errPermanent, err) }

func codeForStatus(status int) string {
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return llm.CodeUnauthorized
	case status == http.StatusTooManyRequests:
		return llm.CodeUnavailable
	case status >= 500:
		return llm.CodeUnavailable
	default:
		return llm.CodeUnavailable
	}
}

func classify(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return &llm.Error{Code: llm.CodeTimeout, Message: "model call exceeded its deadline", Err: err}
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return &llm.Error{Code: llm.CodeTimeout, Message: "model call timed out", Err: err}
	}
	return &llm.Error{Code: llm.CodeUnavailable, Message: "model call failed", Err: err}
}

// MaskSecret keeps the last four characters for `models check` output.
func MaskSecret(s string) string {
	if len(s) <= 4 {
		if s == "" {
			return ""
		}
		return "****"
	}
	return "****" + s[len(s)-4:]
}
