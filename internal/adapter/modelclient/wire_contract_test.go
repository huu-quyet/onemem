package modelclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/platform/config"
)

// recordedRequest is what a fake provider saw.
type recordedRequest struct {
	path string
	auth string
	body map[string]any
}

func recordingServer(t *testing.T) (*httptest.Server, *[]recordedRequest) {
	t.Helper()
	var seen []recordedRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		seen = append(seen, recordedRequest{path: r.URL.Path, auth: r.Header.Get("Authorization"), body: body})
		switch r.URL.Path {
		case "/chat/completions":
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"<think>x</think>summary"}}],"usage":{"prompt_tokens":3,"completion_tokens":1}}`))
		case "/embeddings":
			inputs, _ := body["input"].([]any)
			data := make([]map[string]any, len(inputs))
			for i := range inputs {
				vec := make([]float32, 1024)
				vec[0] = 1
				data[i] = map[string]any{"index": i, "embedding": vec}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &seen
}

// TestOpenAIWireContract checks what a configured endpoint puts on the wire:
// routes, the bearer key, the dimensions switch, extra body fields and the
// <think> filter. A probe must use the route of its own capability.
func TestOpenAIWireContract(t *testing.T) {
	srv, seen := recordingServer(t)
	last := func() recordedRequest { return (*seen)[len(*seen)-1] }
	ctx := context.Background()

	for _, send := range []bool{true, false} {
		embed, err := NewEmbedder(config.ModelEndpoint{BaseURL: srv.URL, Model: "m-embed", Dim: 1024, APIKey: "sk-test", SendDimensions: send})
		if err != nil {
			t.Fatal(err)
		}
		vecs, err := embed.Embed(ctx, llm.KindDocument, []string{"a", "b"})
		if err != nil || len(vecs) != 2 || len(vecs[0]) != 1024 {
			t.Fatalf("Embed = %d vectors, err %v", len(vecs), err)
		}
		if _, sent := last().body["dimensions"]; sent != send {
			t.Fatalf("dimensions sent = %t, want %t", sent, send)
		}
		if last().path != "/embeddings" || last().auth != "Bearer sk-test" {
			t.Fatalf("embed request = %s auth %q", last().path, last().auth)
		}
		if err := embed.Probe(ctx); err != nil || last().path != "/embeddings" {
			t.Fatalf("embed probe: %v on %s", err, last().path)
		}
	}

	chat, err := NewChat(config.ModelEndpoint{BaseURL: srv.URL, Model: "m-chat",
		ExtraBody: map[string]any{"chat_template_kwargs": map[string]any{"enable_thinking": false}}})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := chat.Chat(ctx, llm.ChatRequest{Messages: []llm.Message{{Role: "user", Content: "hi"}}})
	if err != nil || resp.Text != "summary" {
		t.Fatalf("Chat = %q, err %v", resp.Text, err)
	}
	if last().path != "/chat/completions" || last().auth != "" || last().body["chat_template_kwargs"] == nil {
		t.Fatalf("chat request = %+v", last())
	}
	if err := chat.Probe(ctx); err != nil || last().path != "/chat/completions" {
		t.Fatalf("chat probe: %v on %s", err, last().path)
	}
}

func TestEmbedRejectsDuplicateIndex(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[1,0]},{"index":0,"embedding":[0,1]}]}`))
	}))
	defer srv.Close()
	c := newTestClient(t, srv.URL, Settings{Dim: 2})
	if _, err := c.Embed(context.Background(), llm.KindDocument, []string{"a", "b"}); !llm.IsCode(err, llm.CodeUnavailable) {
		t.Fatalf("err = %v, want %s", err, llm.CodeUnavailable)
	}
}

func TestPrefixVersionTracksTheInputTransform(t *testing.T) {
	a := newTestClient(t, "http://127.0.0.1:1", Settings{QueryPrefix: "query: "})
	b := newTestClient(t, "http://127.0.0.1:1", Settings{QueryPrefix: "Instruct: x\nQuery: "})
	c := newTestClient(t, "http://127.0.0.1:1", Settings{QueryPrefix: "query: ", MaxInputTokens: 512})
	if a.PrefixVersion() == b.PrefixVersion() || a.PrefixVersion() == c.PrefixVersion() {
		t.Fatalf("prefix versions collide: %s %s %s", a.PrefixVersion(), b.PrefixVersion(), c.PrefixVersion())
	}
	if a.PrefixVersion() != newTestClient(t, "http://127.0.0.1:1", Settings{QueryPrefix: "query: "}).PrefixVersion() {
		t.Fatal("prefix version is not deterministic")
	}
}

func TestQueryTimeoutDefaultsToFiftyMilliseconds(t *testing.T) {
	c := newTestClient(t, "http://127.0.0.1:1", Settings{})
	if c.QueryTimeout() != llm.DefaultQueryTimeout {
		t.Fatalf("query timeout = %s", c.QueryTimeout())
	}
}
