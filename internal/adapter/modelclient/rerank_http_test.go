package modelclient

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHTTPRerankerCohere(t *testing.T) {
	var gotBody map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rerank" {
			t.Errorf("path = %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer secret" {
			t.Errorf("auth header = %q", r.Header.Get("Authorization"))
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &gotBody)
		io.WriteString(w, `{"results":[{"index":1,"relevance_score":0.9},{"index":0,"relevance_score":0.2}]}`)
	}))
	defer ts.Close()

	h := NewHTTPReranker(HTTPRerankerOptions{BaseURL: ts.URL, Model: "mxbai", APIKey: "secret"})
	scores, err := h.Rerank(context.Background(), "q", []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if len(scores) != 2 || scores[0] != 0.2 || scores[1] != 0.9 {
		t.Fatalf("scores = %v, want [0.2 0.9]", scores)
	}
	if gotBody["query"] != "q" || gotBody["top_n"].(float64) != 2 {
		t.Fatalf("body = %v", gotBody)
	}
}

func TestHTTPRerankerTEI(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if _, ok := body["texts"]; !ok {
			t.Errorf("TEI body missing texts: %v", body)
		}
		io.WriteString(w, `[{"index":0,"score":0.4},{"index":1,"score":0.6}]`)
	}))
	defer ts.Close()

	h := NewHTTPReranker(HTTPRerankerOptions{BaseURL: ts.URL, Format: "tei"})
	scores, err := h.Rerank(context.Background(), "q", []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if scores[0] != 0.4 || scores[1] != 0.6 {
		t.Fatalf("scores = %v", scores)
	}
}

func TestHTTPRerankerReportsStatus(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusBadGateway)
	}))
	defer ts.Close()

	h := NewHTTPReranker(HTTPRerankerOptions{BaseURL: ts.URL})
	_, err := h.Rerank(context.Background(), "q", []string{"a"})
	if err == nil || !strings.Contains(err.Error(), "502") {
		t.Fatalf("err = %v, want status 502", err)
	}
}
