package modelclient

import (
	"context"
	"encoding/json"
	"github.com/huu-quyet/onemem/internal/domain/llm"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func newTestClient(t *testing.T, url string, s Settings) *Client {
	t.Helper()
	s.BaseURL = url
	if s.Model == "" {
		s.Model = "test-model"
	}
	c, err := New(s)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func TestEmbedAppliesPrefixesAndNormalizes(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req embedRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		got = req.Input
		data := make([]map[string]any, len(req.Input))
		for i := range req.Input {
			data[i] = map[string]any{"index": i, "embedding": []float32{3, 4}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL, Settings{Dim: 2, QueryPrefix: "query: ", DocumentPrefix: "passage: "})
	vecs, err := c.Embed(context.Background(), llm.KindQuery, []string{"hello", "world"})
	if err != nil {
		t.Fatalf("Embed: %v", err)
	}
	if got[0] != "query: hello" || got[1] != "query: world" {
		t.Fatalf("inputs = %q", got)
	}
	if math.Abs(float64(vecs[0][0])-0.6) > 1e-6 || math.Abs(float64(vecs[0][1])-0.8) > 1e-6 {
		t.Fatalf("vector = %v, want [0.6 0.8]", vecs[0])
	}

	if _, err := c.Embed(context.Background(), llm.KindDocument, []string{"doc"}); err != nil {
		t.Fatalf("Embed document: %v", err)
	}
	if got[0] != "passage: doc" {
		t.Fatalf("document input = %q", got[0])
	}
}

func TestEmbedRejectsShortVector(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[1,2,3]}]}`))
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL, Settings{Dim: 4})
	_, err := c.Embed(context.Background(), llm.KindQuery, []string{"x"})
	if !llm.IsCode(err, llm.CodeDimMismatch) {
		t.Fatalf("err = %v, want %s", err, llm.CodeDimMismatch)
	}
}

func TestEmbedTruncatesMatryoshkaDimensions(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[1,1,1,1,1,1,1,1]}]}`))
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL, Settings{Dim: 4})
	vecs, err := c.Embed(context.Background(), llm.KindQuery, []string{"x"})
	if err != nil {
		t.Fatalf("Embed: %v", err)
	}
	if len(vecs[0]) != 4 {
		t.Fatalf("len = %d, want 4", len(vecs[0]))
	}
	var sum float64
	for _, f := range vecs[0] {
		sum += float64(f) * float64(f)
	}
	if math.Abs(sum-1) > 1e-6 {
		t.Fatalf("not unit length: %v", sum)
	}
}

func TestEmbedSendsDimensionsWhenEnabled(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[1,0,0,0]}]}`))
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL, Settings{Dim: 4, SendDimensions: true})
	if _, err := c.Embed(context.Background(), llm.KindQuery, []string{"x"}); err != nil {
		t.Fatalf("Embed: %v", err)
	}
	if dim, ok := body["dimensions"].(float64); !ok || int(dim) != 4 {
		t.Fatalf("dimensions = %v, want 4", body["dimensions"])
	}
}

func TestEmbedSplitsBatches(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		var req embedRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		data := make([]map[string]any, len(req.Input))
		for i := range req.Input {
			data[i] = map[string]any{"index": i, "embedding": []float32{1, 0}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL, Settings{Dim: 2, MaxBatch: 2})
	vecs, err := c.Embed(context.Background(), llm.KindQuery, []string{"a", "b", "c", "d", "e"})
	if err != nil {
		t.Fatalf("Embed: %v", err)
	}
	if len(vecs) != 5 || requests != 3 {
		t.Fatalf("vectors = %d, requests = %d; want 5 and 3", len(vecs), requests)
	}
}

func TestChatStripsThinkingAndCountsTokens(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body chatRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if _, ok := body.ExtraBody["chat_template_kwargs"]; ok {
			t.Fatal("extra body leaked into the typed struct")
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"<think>hmm</think>The user likes tea."}}],"usage":{"prompt_tokens":11,"completion_tokens":5}}`))
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL, Settings{})
	resp, err := c.Chat(context.Background(), llm.ChatRequest{Messages: []llm.Message{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if resp.Text != "The user likes tea." {
		t.Fatalf("text = %q", resp.Text)
	}
	if resp.InputTokens != 11 || resp.OutputTokens != 5 {
		t.Fatalf("usage = %+v", resp)
	}
}

func TestChatMergesExtraBody(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer srv.Close()

	s := Settings{ExtraBody: map[string]any{"chat_template_kwargs": map[string]any{"enable_thinking": false}}}
	c := newTestClient(t, srv.URL, s)
	if _, err := c.Chat(context.Background(), llm.ChatRequest{Messages: []llm.Message{{Role: "user", Content: "hi"}}}); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	kwargs, ok := body["chat_template_kwargs"].(map[string]any)
	if !ok || kwargs["enable_thinking"] != false {
		t.Fatalf("body = %v", body)
	}
}

func TestUnauthorizedIsCoded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"bad key"}`))
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL, Settings{APIKey: "secret"})
	_, err := c.Embed(context.Background(), llm.KindQuery, []string{"x"})
	if !llm.IsCode(err, llm.CodeUnauthorized) {
		t.Fatalf("err = %v, want %s", err, llm.CodeUnauthorized)
	}
}

func TestDeadlineIsCodedAsTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL, Settings{})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := c.Embed(ctx, llm.KindQuery, []string{"x"})
	if !llm.IsCode(err, llm.CodeTimeout) {
		t.Fatalf("err = %v, want %s", err, llm.CodeTimeout)
	}
}

func TestNewRejectsAnIncompleteEndpoint(t *testing.T) {
	if _, err := New(Settings{Model: "m"}); err == nil {
		t.Fatal("a client without a base URL was built")
	}
	if _, err := New(Settings{BaseURL: "http://127.0.0.1:1", Capability: "vision"}); err == nil {
		t.Fatal("unknown capability accepted")
	}
}

func TestStripThinking(t *testing.T) {
	cases := map[string]string{
		"<think>a</think>done": "done",
		"plain":                "plain",
		"<think>open":          "",
		"a<think>b</think>c":   "ac",
	}
	for in, want := range cases {
		if got := StripThinking(in); got != want {
			t.Fatalf("StripThinking(%q) = %q, want %q", in, got, want)
		}
	}
}
