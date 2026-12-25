package modelclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"time"
)

// RerankFormat selects the rerank wire format. The two common local servers
// differ only in the document field and the score envelope: llama.cpp and
// Cohere-compatible servers take `documents` and return `results`, while
// Hugging Face text-embeddings-inference takes `texts` and returns an array.
type RerankFormat string

const (
	RerankFormatCohere RerankFormat = "cohere"
	RerankFormatTEI    RerankFormat = "tei"
)

// HTTPRerankerOptions configures the OpenAI-compatible-adjacent rerank client.
// Rerank has no OpenAI standard, so the endpoint is described by
// the same profile plus two optional ExtraBody keys: rerank_path and
// rerank_format ("cohere" or "tei").
type HTTPRerankerOptions struct {
	BaseURL string
	Path    string
	Model   string
	APIKey  string
	// AuthHeader and Headers mean the same as in Settings.
	AuthHeader string
	Headers    map[string]string
	Timeout    time.Duration
	Format     string
}

// HTTPReranker scores documents against a query over one HTTP call.
type HTTPReranker struct {
	endpoint   string
	model      string
	apiKey     string
	authHeader string
	headers    map[string]string
	format     RerankFormat
	http       *http.Client
}

// NewHTTPReranker builds a reranker. An empty path means /rerank and an empty
// format means the Cohere-shaped envelope.
func NewHTTPReranker(o HTTPRerankerOptions) *HTTPReranker {
	path := strings.TrimSpace(o.Path)
	if path == "" {
		path = "/rerank"
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	timeout := o.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	format := RerankFormat(strings.ToLower(strings.TrimSpace(o.Format)))
	if format != RerankFormatTEI {
		format = RerankFormatCohere
	}
	return &HTTPReranker{
		endpoint:   strings.TrimRight(o.BaseURL, "/") + path,
		model:      o.Model,
		apiKey:     o.APIKey,
		authHeader: o.AuthHeader,
		headers:    o.Headers,
		format:     format,
		http:       &http.Client{Timeout: timeout, CheckRedirect: refuseOtherHost},
	}
}

// Model names the configured reranker profile.
func (h *HTTPReranker) Model() string { return h.model }

type wireRerankResult struct {
	Index          int      `json:"index"`
	Score          *float64 `json:"score"`
	RelevanceScore *float64 `json:"relevance_score"`
}

// Rerank returns one score per document in the input order.
func (h *HTTPReranker) Rerank(ctx context.Context, query string, docs []string) ([]float64, error) {
	if h == nil || h.endpoint == "" {
		return nil, fmt.Errorf("rerank: no endpoint configured")
	}
	if len(docs) == 0 {
		return nil, nil
	}

	var payload map[string]any
	if h.format == RerankFormatTEI {
		payload = map[string]any{"query": query, "texts": docs}
	} else {
		payload = map[string]any{"query": query, "documents": docs, "top_n": len(docs)}
		if h.model != "" {
			payload["model"] = h.model
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("rerank: encode request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("rerank: build request: %w", err)
	}
	setHeaders(req, h.apiKey, h.authHeader, h.headers)
	resp, err := h.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("rerank: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("rerank: read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("rerank: status %d", resp.StatusCode)
	}

	var results []wireRerankResult
	if h.format == RerankFormatTEI {
		if err := json.Unmarshal(raw, &results); err != nil {
			return nil, fmt.Errorf("rerank: decode response: %w", err)
		}
	} else {
		var envelope struct {
			Results []wireRerankResult `json:"results"`
		}
		if err := json.Unmarshal(raw, &envelope); err != nil {
			return nil, fmt.Errorf("rerank: decode response: %w", err)
		}
		results = envelope.Results
	}

	scores := make([]float64, len(docs))
	for i := range scores {
		scores[i] = math.NaN()
	}
	for _, item := range results {
		if item.Index < 0 || item.Index >= len(docs) {
			return nil, fmt.Errorf("rerank: index %d out of range", item.Index)
		}
		switch {
		case item.Score != nil:
			scores[item.Index] = *item.Score
		case item.RelevanceScore != nil:
			scores[item.Index] = *item.RelevanceScore
		default:
			return nil, fmt.Errorf("rerank: result %d has no score", item.Index)
		}
	}
	for i, score := range scores {
		if math.IsNaN(score) {
			return nil, fmt.Errorf("rerank: no score for document %d", i)
		}
	}
	return scores, nil
}
