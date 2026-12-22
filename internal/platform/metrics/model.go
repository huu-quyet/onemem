package metrics

import (
	"context"
	"errors"
	"time"

	"github.com/huu-quyet/onemem/internal/domain/llm"
)

// WrapEmbedder times every embedding call. A nil Metrics or nil embedder returns
// the argument unchanged, so wiring stays unconditional in serve.go.
func (m *Metrics) WrapEmbedder(e llm.Embedder) llm.Embedder {
	if m == nil || e == nil {
		return e
	}
	return &embedder{Embedder: e, m: m}
}

// WrapChatter times every chat call and counts the provider-reported tokens.
func (m *Metrics) WrapChatter(c llm.Chatter) llm.Chatter {
	if m == nil || c == nil {
		return c
	}
	return &chatter{Chatter: c, m: m}
}

// WrapReranker times every rerank call.
func (m *Metrics) WrapReranker(r llm.Reranker) llm.Reranker {
	if m == nil || r == nil {
		return r
	}
	return &reranker{Reranker: r, m: m}
}

type embedder struct {
	llm.Embedder
	m *Metrics
}

func (e *embedder) Embed(ctx context.Context, kind llm.Kind, texts []string) ([][]float32, error) {
	start := time.Now()
	out, err := e.Embedder.Embed(ctx, kind, texts)
	e.m.observeModel("embed", time.Since(start), errorCode(err), err != nil)
	return out, err
}

// QueryTimeout and PrefixVersion forward to the wrapped embedder so timing it
// does not hide the recall deadline or the C5 key fingerprint from callers that
// look for those optional interfaces. Zero and empty mean "not provided".
func (e *embedder) QueryTimeout() time.Duration {
	if qt, ok := e.Embedder.(llm.QueryTimeouter); ok {
		return qt.QueryTimeout()
	}
	return 0
}

func (e *embedder) PrefixVersion() string {
	if pv, ok := e.Embedder.(llm.PrefixVersioner); ok {
		return pv.PrefixVersion()
	}
	return ""
}

type chatter struct {
	llm.Chatter
	m *Metrics
}

func (c *chatter) Chat(ctx context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	start := time.Now()
	out, err := c.Chatter.Chat(ctx, req)
	c.m.observeModel("chat", time.Since(start), errorCode(err), err != nil)
	if err == nil {
		c.m.addTokens("chat", out.InputTokens, out.OutputTokens)
	}
	return out, err
}

type reranker struct {
	llm.Reranker
	m *Metrics
}

func (r *reranker) Rerank(ctx context.Context, query string, docs []string) ([]float64, error) {
	start := time.Now()
	out, err := r.Reranker.Rerank(ctx, query, docs)
	r.m.observeModel("rerank", time.Since(start), errorCode(err), err != nil)
	return out, err
}

// errorCode extracts the stable modelclient code; any other error is "other"
// once it passes through closed(), so error text never reaches a label.
func errorCode(err error) string {
	var me *llm.Error
	if errors.As(err, &me) {
		return me.Code
	}
	return ""
}
