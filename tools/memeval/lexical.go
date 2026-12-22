package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/domain/tokens"
	"github.com/huu-quyet/onemem/internal/usecase/assemble"
	"github.com/huu-quyet/onemem/internal/usecase/retrieve"
)

// lexicalRecallBodyLimit bounds the recall request the lexical baseline reads.
const lexicalRecallBodyLimit = 1 << 20

// LexicalSource is the value reported for a -lexical-baseline run.
const LexicalSource = "p0-lexical-facts"

// lexicalRecall answers POST /v1/recall with the P0 retrieval path only: one
// lexical fact source (retrieve.Retriever.Facts, AND then OR), no event
// journal, no vectors, no RRF/MMR fusion, no rerank, assembled into the facts
// block. Every other route, including ingest, goes to the real hub handler, so
// the stored memory is identical to a fused run and only retrieval differs.
func lexicalRecall(next http.Handler, st *postgres.Store, authn auth.Authenticator, pol policy.Policy) http.Handler {
	retriever := &retrieve.Retriever{Store: st}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/recall" {
			next.ServeHTTP(w, r)
			return
		}
		principal, err := authn.Authenticate(r.Context(), r)
		if err != nil {
			http.Error(w, "unauthenticated", http.StatusUnauthorized)
			return
		}
		var req struct {
			Query string   `json:"query"`
			TopK  int      `json:"top_k"`
			Kinds []string `json:"kinds"`
		}
		dec := json.NewDecoder(io.LimitReader(r.Body, lexicalRecallBodyLimit))
		if err := dec.Decode(&req); err != nil || strings.TrimSpace(req.Query) == "" {
			http.Error(w, "query is required", http.StatusBadRequest)
			return
		}
		scope := domain.Scope{TenantID: principal.TenantID, UserID: principal.UserID, AgentID: principal.AgentID}
		facts, err := retriever.Facts(r.Context(), scope, domain.Query{Text: req.Query, Limit: req.TopK, Kinds: req.Kinds}, pol)
		if err != nil {
			http.Error(w, "recall failed: "+err.Error(), http.StatusInternalServerError)
			return
		}
		built := assemble.Build(assemble.Input{Facts: facts, UserMessage: req.Query, Policy: pol})

		var out recallResponse
		out.Items = make([]recallItem, 0, len(facts))
		for _, f := range facts {
			item := recallItem{ID: f.ID, Kind: f.Kind, Content: f.Content, Score: f.Score, Tokens: tokens.Estimate(f.Content)}
			if f.Provenance != "" {
				item.Provenance.EventIDs = strings.Split(f.Provenance, ",")
			}
			out.Items = append(out.Items, item)
		}
		out.Context.Rendered = built.Rendered
		out.Context.Tokens = built.Tokens
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(out); err != nil {
			// The client sees a truncated body and fails its decode; nothing
			// else can be reported once the status line is written.
			return
		}
	})
}
