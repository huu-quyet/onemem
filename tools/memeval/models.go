package main

import (
	"fmt"

	"github.com/huu-quyet/onemem/internal/adapter/modelclient"
	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/platform/config"
)

// evalModels is the optional model wiring of a run. Every field is nil unless
// the matching flag asked for it, and each one is built from the same process
// plane (`config.LoadModels`) that `onemem serve` reads,
// so a harness run measures the configuration an operator would deploy.
type evalModels struct {
	Embedder llm.Embedder
	Reranker llm.Reranker
	Chatter  llm.Chatter
}

// modelsInfo is what the report records about the models a run used. It never
// contains an endpoint or a key: names and widths only.
type modelsInfo struct {
	Embed          string `json:"embed_model,omitempty"`
	EmbedDim       int    `json:"embed_dim,omitempty"`
	EmbedTimeoutMS int64  `json:"embed_query_timeout_ms,omitempty"`
	Rerank         string `json:"rerank_model,omitempty"`
	RerankTopIn    int    `json:"rerank_top_in,omitempty"`
	RerankTopOut   int    `json:"rerank_top_out,omitempty"`
	RerankTimeout  int    `json:"rerank_timeout_ms,omitempty"`
	RerankDocChars int    `json:"rerank_max_doc_chars,omitempty"`
	Extract        string `json:"extract_model,omitempty"`
	ExtractPrompt  string `json:"extract_prompt_version,omitempty"`
	ExtractAccept  string `json:"extract_auto_accept,omitempty"`
	ExtractNoNotes bool   `json:"extract_notes_skipped,omitempty"`
	// Cassette is record or replay when the run used a model cassette.
	Cassette string `json:"cassette_mode,omitempty"`
}

// modelNeeds says which capabilities a run requires.
type modelNeeds struct {
	Embed, Rerank, Chat bool
}

// loadEvalModels builds the requested capabilities. A requested capability
// that is not configured is an error: silently measuring without it would
// record a lexical number under a model label.
func loadEvalModels(need modelNeeds, load func() (config.Models, error)) (evalModels, error) {
	var out evalModels
	if !need.Embed && !need.Rerank && !need.Chat {
		return out, nil
	}
	models, err := load()
	if err != nil {
		return out, err
	}
	if need.Embed {
		if !models.Embedding.Configured() || models.Embedding.Dim <= 0 {
			return out, fmt.Errorf("-embed requires ONEMEM_EMBEDDING_BASE_URL, _MODEL and _DIM: each evaluation database is initialized at that width")
		}
		client, err := modelclient.NewEmbedder(models.Embedding)
		if err != nil {
			return out, err
		}
		out.Embedder = client
	}
	if need.Rerank {
		if !models.Rerank.Configured() {
			return out, fmt.Errorf("-rerank requires ONEMEM_RERANK_BASE_URL")
		}
		out.Reranker = modelclient.NewReranker(models.Rerank)
	}
	if need.Chat {
		if !models.LLM.Configured() {
			return out, fmt.Errorf("a model judge or -extract requires ONEMEM_LLM_BASE_URL and ONEMEM_LLM_MODEL")
		}
		client, err := modelclient.NewChat(models.LLM)
		if err != nil {
			return out, err
		}
		out.Chatter = client
	}
	return out, nil
}

// queryTimeoutMS reports the recall hot-path deadline of an embedder, or zero.
func queryTimeoutMS(emb llm.Embedder) int64 {
	if t, ok := emb.(llm.QueryTimeouter); ok {
		return t.QueryTimeout().Milliseconds()
	}
	return 0
}
