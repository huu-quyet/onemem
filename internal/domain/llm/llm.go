// Package llm declares the model capabilities the use cases depend on: text
// embedding, chat completion and reranking. Implementations live in adapters.
package llm

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Kind tells the embedder whether a text is a stored document or a search
// query; providers with instruction prefixes need the distinction.
type Kind string

const (
	KindQuery    Kind = "query"
	KindDocument Kind = "document"
)

// Degrade codes surface in the /v1/recall and /v1/compact responses.
const (
	CodeDimMismatch     = "embedding_dim_mismatch"
	CodeNoEmbedding     = "no_embedding"
	CodeTimeout         = "embed_timeout"
	CodeUnavailable     = "model_unavailable"
	CodeUnauthorized    = "model_unauthorized"
	CodeBudgetExhausted = "model_budget_exhausted"
	// CodeNoSummaryModel: compaction wanted a model summary and no chat
	// profile is configured (or the tenant policy names an unknown profile).
	CodeNoSummaryModel = "no_summary_model"
	// CodeSummaryTimeout: the summary chat call exceeded its deadline.
	CodeSummaryTimeout = "summary_timeout"
)

// Capabilities a profile can serve. The capability picks the preset default
// model and what `models check` probes.
const (
	CapabilityEmbed  = "embed"
	CapabilityChat   = "chat"
	CapabilityRerank = "rerank"
)

// DefaultQueryTimeout bounds a query embedding on the recall hot path when the
// profile sets no query_timeout_ms.
const DefaultQueryTimeout = 50 * time.Millisecond

// Error is a model failure with a stable code the caller can degrade on.
type Error struct {
	Code    string
	Status  int
	Message string
	Err     error
}

func (e *Error) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s: %s: %v", e.Code, e.Message, e.Err)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func (e *Error) Unwrap() error { return e.Err }

// IsCode reports whether err is a *Error with the given code.
func IsCode(err error, code string) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == code
}

// Embedder turns text into vectors. Dim is the vector width the provider
// returns, which must equal index_meta.embedding_dimension.
type Embedder interface {
	Model() string
	Dim() int
	Embed(ctx context.Context, kind Kind, texts []string) ([][]float32, error)
}

// QueryTimeouter is implemented by embedders that carry a configured recall
// hot-path deadline (the HTTP client does).
type QueryTimeouter interface {
	QueryTimeout() time.Duration
}

// PrefixVersioner is implemented by embedders that can fingerprint the
// transformation from text to provider input (the HTTP client does). C5 keys use it.
type PrefixVersioner interface {
	PrefixVersion() string
}

// Message is one chat turn.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// ChatRequest is a provider-neutral completion request.
type ChatRequest struct {
	Messages    []Message
	Temperature *float64
	MaxTokens   int
	JSON        bool
}

// ChatResponse is the completion plus the token counters the budget needs.
type ChatResponse struct {
	Text         string
	InputTokens  int
	OutputTokens int
}

// Chatter is the summarizer/extractor seam.
type Chatter interface {
	Model() string
	Chat(ctx context.Context, req ChatRequest) (ChatResponse, error)
}

// Reranker scores documents against a query, highest first.
type Reranker interface {
	Model() string
	Rerank(ctx context.Context, query string, docs []string) ([]float64, error)
}
