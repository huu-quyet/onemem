package cli

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/huu-quyet/onemem/internal/platform/config"
)

// A chat-only and a rerank-only server must pass `models check`: each profile
// is probed on its own route, never through /embeddings.
func TestProbeProfileUsesTheCapabilityRoute(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		switch r.URL.Path {
		case "/chat/completions":
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"pong"}}]}`))
		case "/rerank":
			_, _ = w.Write([]byte(`{"results":[{"index":0,"relevance_score":0.9}]}`))
		case "/embeddings":
			_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[1,0]}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cases := []struct {
		probe      func(context.Context, config.ModelEndpoint) (string, error)
		wantPath   string
		wantDetail string
	}{
		{probeEmbedding, "/embeddings", "embed dim=2"},
		{probeChat, "/chat/completions", "chat"},
		{probeRerank, "/rerank", "rerank"},
	}
	for _, tc := range cases {
		t.Run(tc.wantDetail, func(t *testing.T) {
			paths = nil
			detail, err := tc.probe(context.Background(), config.ModelEndpoint{BaseURL: srv.URL, Model: "m", Dim: 2})
			if err != nil {
				t.Fatalf("probe: %v", err)
			}
			if detail != tc.wantDetail {
				t.Fatalf("detail = %q, want %q", detail, tc.wantDetail)
			}
			if len(paths) != 1 || paths[0] != tc.wantPath {
				t.Fatalf("paths = %v, want [%s]", paths, tc.wantPath)
			}
		})
	}
}

func TestValidateEmbedInitNeedsBackupConfirmationForReset(t *testing.T) {
	if err := validateEmbedInit("m", 768, false, false); err != nil {
		t.Fatalf("plain init rejected: %v", err)
	}
	if err := validateEmbedInit("m", 768, true, false); err == nil || !strings.Contains(err.Error(), "--i-have-a-backup") {
		t.Fatalf("reset without backup confirmation: err = %v", err)
	}
	if err := validateEmbedInit("m", 768, true, true); err != nil {
		t.Fatalf("confirmed reset rejected: %v", err)
	}
	for _, tc := range []struct {
		model string
		dim   int
	}{{"", 768}, {"m", 0}, {"m", 4096}} {
		if err := validateEmbedInit(tc.model, tc.dim, false, false); err == nil {
			t.Fatalf("validateEmbedInit(%q, %d) accepted", tc.model, tc.dim)
		}
	}
}
