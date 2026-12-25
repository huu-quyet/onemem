// Package modelclient is the only place that talks to a model provider.
//
// The hub has no LLM on the request path except the optional query embedding
// and rerank calls, so this package stays small: one OpenAI-compatible wire
// client, capability-aware, with the process-plane configuration in Settings.
// Policy never carries credentials or tuning parameters.
package modelclient

import "time"

// Settings is the resolved process-plane configuration for one profile.
type Settings struct {
	BaseURL string
	Model   string
	APIKey  string
	// AuthHeader carries the key as it is; empty means a bearer token. Headers
	// go out with every request.
	AuthHeader string
	Headers    map[string]string

	// Path and Format describe an embedding endpoint that is not OpenAI-shaped.
	Path   string
	Format string

	Dim int
	// SendDimensions asks the server for Dim-wide vectors. Turn it off for a
	// server that rejects the `dimensions` field; the client then truncates.
	SendDimensions bool
	MaxInputTokens int
	MaxBatch       int

	QueryPrefix    string
	DocumentPrefix string

	Temperature *float64
	TopP        *float64
	MaxTokens   int

	Timeout time.Duration
	// QueryTimeout is the recall hot-path deadline for one query embedding
	// (ONEMEM_EMBEDDING_QUERY_TIMEOUT_MS); the retriever reads it through
	// Client.QueryTimeout. Query embeddings are never retried. Zero means
	// DefaultQueryTimeout.
	QueryTimeout time.Duration
	// MaxRetries applies to document embeddings and chat calls, clamped to
	// [0, MaxRetriesLimit]; RetryBackoff is the first wait (exponential,
	// jittered, capped).
	MaxRetries   int
	RetryBackoff time.Duration
	// CircuitFailures consecutive provider failures open the circuit for
	// CircuitCooldown. Zero uses the defaults; a negative count disables it.
	CircuitFailures int
	CircuitCooldown time.Duration

	// Capability is embed or chat; empty means embed. It selects the probe.
	Capability string

	// ExtraBody is merged into every request body for provider-specific knobs.
	ExtraBody map[string]any
}
