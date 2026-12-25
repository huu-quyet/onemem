package modelclient

import (
	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/platform/config"
)

// NewEmbedder builds the embedding client of one configured endpoint.
func NewEmbedder(e config.ModelEndpoint) (*Client, error) {
	return New(settingsFrom(e, llm.CapabilityEmbed))
}

// NewChat builds the chat client of one configured endpoint.
func NewChat(e config.ModelEndpoint) (*Client, error) {
	return New(settingsFrom(e, llm.CapabilityChat))
}

// NewReranker builds the rerank client of one configured endpoint.
func NewReranker(e config.ModelEndpoint) *HTTPReranker {
	return NewHTTPReranker(HTTPRerankerOptions{
		BaseURL: e.BaseURL, Path: e.Path, Model: e.Model, APIKey: e.APIKey, Timeout: e.Timeout, Format: e.Format,
		AuthHeader: e.AuthHeader, Headers: e.Headers,
	})
}

func settingsFrom(e config.ModelEndpoint, capability string) Settings {
	return Settings{
		BaseURL: e.BaseURL, Model: e.Model, APIKey: e.APIKey, Capability: capability, ExtraBody: e.ExtraBody,
		AuthHeader: e.AuthHeader, Headers: e.Headers, Path: e.Path, Format: e.Format,
		Dim: e.Dim, SendDimensions: e.SendDimensions, MaxInputTokens: e.MaxInputTokens, MaxBatch: e.MaxBatch,
		QueryPrefix: e.QueryPrefix, DocumentPrefix: e.DocumentPrefix, QueryTimeout: e.QueryTimeout,
		Temperature: e.Temperature, TopP: e.TopP, MaxTokens: e.MaxTokens,
		Timeout: e.Timeout, MaxRetries: e.MaxRetries, RetryBackoff: e.RetryBackoff,
		CircuitFailures: e.CircuitFailures, CircuitCooldown: e.CircuitCooldown,
	}
}
