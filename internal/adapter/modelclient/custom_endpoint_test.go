package modelclient

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/platform/config"
)

// TestBatchEmbeddingEndpoint covers a server that is not OpenAI-shaped: its
// route, its body, the key in its own header, and vectors kept in input order.
func TestBatchEmbeddingEndpoint(t *testing.T) {
	var path string
	var header http.Header
	var body map[string]any
	reply := `{"embeddings":[[3,4,9],[0,2,9]],"dimension":3}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, header, body = r.URL.Path, r.Header.Clone(), nil
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = w.Write([]byte(reply))
	}))
	defer srv.Close()
	c, err := NewEmbedder(config.ModelEndpoint{BaseURL: srv.URL + "/", Model: "m", Dim: 2, Format: "batch",
		APIKey: "k", AuthHeader: "X-API-Key", Headers: map[string]string{"X-Org": "7"}})
	if err != nil {
		t.Fatal(err)
	}
	vecs, err := c.Embed(context.Background(), llm.KindDocument, []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(float64(vecs[0][0])-0.6) > 1e-6 || len(vecs[0]) != 2 || vecs[1][1] != 1 {
		t.Fatalf("vectors = %v", vecs)
	}
	if path != "/embed-batch" || header.Get("X-API-Key") != "k" || header.Get("Authorization") != "" || header.Get("X-Org") != "7" {
		t.Fatalf("path %s, headers %v", path, header)
	}
	if texts, _ := body["texts"].([]any); len(texts) != 2 || body["normalize"] != true {
		t.Fatalf("body = %v", body)
	}
	if _, err := c.Embed(context.Background(), llm.KindDocument, []string{"only one"}); !llm.IsCode(err, llm.CodeUnavailable) {
		t.Fatalf("two vectors for one input: err = %v", err)
	}
	reply = `{"embeddings":[[1]]}`
	if _, err := c.Embed(context.Background(), llm.KindDocument, []string{"narrow"}); !llm.IsCode(err, llm.CodeDimMismatch) {
		t.Fatalf("narrow vector: err = %v", err)
	}
}

func TestRerankKeyInItsOwnHeader(t *testing.T) {
	var header http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header = r.Header.Clone()
		_, _ = w.Write([]byte(`{"results":[{"index":0,"score":0.5}]}`))
	}))
	defer srv.Close()
	r := NewReranker(config.ModelEndpoint{BaseURL: srv.URL, Model: "m", APIKey: "k", AuthHeader: "X-API-Key"})
	if _, err := r.Rerank(context.Background(), "q", []string{"d"}); err != nil {
		t.Fatal(err)
	}
	if header.Get("X-API-Key") != "k" || header.Get("Authorization") != "" {
		t.Fatalf("headers = %v", header)
	}
}

// TestRedirectDoesNotCarryTheKeyAway: a 307 to another host would repeat the
// memory content and a custom key header there.
func TestRedirectDoesNotCarryTheKeyAway(t *testing.T) {
	reached := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	e := config.ModelEndpoint{BaseURL: srv.URL, Model: "m", APIKey: "k", AuthHeader: "X-API-Key", Format: "batch"}
	c, err := NewEmbedder(e)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Embed(context.Background(), llm.KindQuery, []string{"a"}); err == nil {
		t.Fatal("embedding followed the redirect")
	}
	e.Format = ""
	if _, err := NewReranker(e).Rerank(context.Background(), "q", []string{"d"}); err == nil {
		t.Fatal("rerank followed the redirect")
	}
	if reached {
		t.Fatal("the other host was called")
	}
}
