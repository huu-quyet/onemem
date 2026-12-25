package main

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/huu-quyet/onemem/internal/domain/llm"
)

type countingChatter struct{ calls int }

func (c *countingChatter) Model() string { return "chat-x" }
func (c *countingChatter) Chat(_ context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	c.calls++
	return llm.ChatResponse{Text: "answer to " + req.Messages[0].Content, InputTokens: 3}, nil
}

type fixedEmbedder struct{ calls int }

func (e *fixedEmbedder) Model() string { return "embed-x" }
func (e *fixedEmbedder) Dim() int      { return 2 }
func (e *fixedEmbedder) Embed(_ context.Context, _ llm.Kind, texts []string) ([][]float32, error) {
	e.calls++
	out := make([][]float32, len(texts))
	for i := range texts {
		out[i] = []float32{float32(i), 0.5}
	}
	return out, nil
}

func TestCassetteRecordsThenReplaysWithoutModels(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "run.cassette.jsonl")
	chat, emb := &countingChatter{}, &fixedEmbedder{}

	rec, err := openCassette(path, cassetteRecord)
	if err != nil {
		t.Fatal(err)
	}
	live, err := recordModels(rec, evalModels{Chatter: chat, Embedder: emb})
	if err != nil {
		t.Fatal(err)
	}
	req := llm.ChatRequest{Messages: []llm.Message{{Role: "user", Content: "q1"}}}
	first, err := live.Chatter.Chat(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	// The same request is answered from the cassette, not the model.
	if _, err := live.Chatter.Chat(ctx, req); err != nil || chat.calls != 1 {
		t.Fatalf("repeat call hit the model: calls=%d err=%v", chat.calls, err)
	}
	vecs, err := live.Embedder.Embed(ctx, llm.KindQuery, []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}

	play, err := openCassette(path, cassetteReplay)
	if err != nil {
		t.Fatal(err)
	}
	models, err := replayModels(play, modelNeeds{Chat: true, Embed: true})
	if err != nil {
		t.Fatal(err)
	}
	if models.Chatter.Model() != "chat-x" || models.Embedder.Dim() != 2 {
		t.Fatalf("header not restored: %s %d", models.Chatter.Model(), models.Embedder.Dim())
	}
	again, err := models.Chatter.Chat(ctx, req)
	if err != nil || again.Text != first.Text || again.InputTokens != 3 {
		t.Fatalf("replayed chat = %+v, %v; want %+v", again, err, first)
	}
	replayVecs, err := models.Embedder.Embed(ctx, llm.KindQuery, []string{"a", "b"})
	if err != nil || len(replayVecs) != 2 || replayVecs[1][0] != vecs[1][0] {
		t.Fatalf("replayed embed = %v, %v", replayVecs, err)
	}
	// Batches differ from run to run; a text keeps its vector.
	if v, err := models.Embedder.Embed(ctx, llm.KindQuery, []string{"b"}); err != nil || v[0][0] != vecs[1][0] {
		t.Fatalf("one text of a recorded batch = %v, %v", v, err)
	}
	// An unrecorded request fails instead of reaching a model.
	other := llm.ChatRequest{Messages: []llm.Message{{Role: "user", Content: "q2"}}}
	if _, err := models.Chatter.Chat(ctx, other); !errors.Is(err, errCassetteMiss) {
		t.Fatalf("miss = %v, want errCassetteMiss", err)
	}
	// A capability the cassette never recorded is refused up front.
	if _, err := replayModels(play, modelNeeds{Rerank: true}); err == nil {
		t.Fatal("replay without a recorded reranker was accepted")
	}
}
