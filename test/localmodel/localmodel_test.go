//go:build localmodel

// Package localmodel exercises a real local OpenAI-compatible server. It is
// opt-in because it needs GPU memory and downloaded weights: run it with
// `make test-localmodel` after `scripts/local-models/start-*.ps1`.
package localmodel

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/modelclient"
	"github.com/huu-quyet/onemem/internal/domain/llm"
)

func localSettings(t *testing.T) (modelclient.Settings, string) {
	t.Helper()
	base := os.Getenv("ONEMEM_LOCAL_URL")
	if base == "" {
		base = "http://127.0.0.1:8081/v1"
	}
	model := os.Getenv("ONEMEM_LOCAL_EMBED_MODEL")
	if model == "" {
		t.Skip("set ONEMEM_LOCAL_EMBED_MODEL to run against a local embedding server")
	}
	dim := 1024
	return modelclient.Settings{
		BaseURL: base,
		Model:   model,
		Dim:     dim,
		Timeout: 60 * time.Second,
		APIKey:  os.Getenv("ONEMEM_LOCAL_API_KEY"),
	}, model
}

func TestLocalEmbeddingWidth(t *testing.T) {
	settings, model := localSettings(t)
	client, err := modelclient.New(settings)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := client.Ping(ctx); err != nil {
		t.Fatalf("local server unreachable at %s: %v", settings.BaseURL, err)
	}
	vecs, err := client.Embed(ctx, llm.KindQuery, []string{"local model smoke test"})
	if err != nil {
		t.Fatalf("Embed via %s: %v", model, err)
	}
	if len(vecs) != 1 || len(vecs[0]) != settings.Dim {
		t.Fatalf("got %d vectors of width %d, want 1x%d", len(vecs), len(vecs[0]), settings.Dim)
	}
	var norm float64
	for _, f := range vecs[0] {
		norm += float64(f) * float64(f)
	}
	if norm < 0.99 || norm > 1.01 {
		t.Fatalf("vector is not normalized: |v|^2 = %f", norm)
	}
}

func TestLocalChatReplies(t *testing.T) {
	settings, _ := localSettings(t)
	chatModel := os.Getenv("ONEMEM_LOCAL_CHAT_MODEL")
	if chatModel == "" {
		t.Skip("set ONEMEM_LOCAL_CHAT_MODEL to exercise the local chat endpoint")
	}
	settings.Model = chatModel
	settings.Dim = 0
	client, err := modelclient.New(settings)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	resp, err := client.Chat(ctx, llm.ChatRequest{
		Messages:  []llm.Message{{Role: "user", Content: "Reply with the single word: ready"}},
		MaxTokens: 12,
	})
	if err != nil {
		t.Fatalf("Chat via %s: %v", chatModel, err)
	}
	if resp.Text == "" {
		t.Fatal("empty chat reply")
	}
}
