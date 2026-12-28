package httpserver

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/platform/tracing"
	"github.com/huu-quyet/onemem/internal/usecase/assemble"
	"github.com/huu-quyet/onemem/internal/usecase/recall"
)

type recallScope struct {
	AgentID   string `json:"agent_id"`
	SessionID string `json:"session_id"`
	// ScopeKey names the project the turn runs in. It is a hash of the working
	// directory and git remote, never a path, and is empty outside a project.
	ScopeKey string `json:"scope_key,omitempty"`
}

type recallFilters struct {
	MinConfidence float64  `json:"min_confidence"`
	ValidAt       string   `json:"valid_at"`
	Tags          []string `json:"tags"`
}

type recallRequest struct {
	Query          string        `json:"query"`
	Scope          recallScope   `json:"scope"`
	BudgetTokens   int           `json:"budget_tokens"`
	Kinds          []string      `json:"kinds"`
	Filters        recallFilters `json:"filters"`
	TopK           int           `json:"top_k"`
	IncludeContext bool          `json:"include_context"`
	// TurnID and RunID are the ids the caller puts on the events of this turn.
	TurnID   string `json:"turn_id"`
	RunID    string `json:"run_id"`
	TenantID string `json:"tenant_id"`
	UserID   string `json:"user_id"`
}

type recallItem struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind"`
	Content    string     `json:"content"`
	Score      float64    `json:"score"`
	Confidence float64    `json:"confidence"`
	ValidFrom  *time.Time `json:"valid_from,omitempty"`
	ValidTo    *time.Time `json:"valid_to"`
	Provenance provRef    `json:"provenance"`
	Tokens     int        `json:"tokens"`
	Status     string     `json:"status,omitempty"`
}

type provRef struct {
	EventIDs []string `json:"event_ids"`
}

type contextBlock struct {
	ID     string `json:"id"`
	Tokens int    `json:"tokens"`
}

type recallContext struct {
	Rendered string         `json:"rendered"`
	Tokens   int            `json:"tokens"`
	Blocks   []contextBlock `json:"blocks"`
}

type cacheInfo struct {
	C3 string `json:"c3"`
	// C6 is the semantic recall cache status: hit, miss or off. It is omitted
	// when the tenant policy does not opt in.
	C6       string `json:"c6,omitempty"`
	EpochHot int64  `json:"epoch_hot"`
	// Hint marks the provider-cacheable prefix of context.rendered. It is only
	// present when the request asked for context and a stable block is non-empty.
	Hint *assemble.Hint `json:"hint,omitempty"`
}

type recallResponse struct {
	Items     []recallItem   `json:"items"`
	Context   *recallContext `json:"context,omitempty"`
	Cache     cacheInfo      `json:"cache"`
	Degraded  []string       `json:"degraded,omitempty"`
	TraceID   string         `json:"trace_id,omitempty"`
	RequestID string         `json:"request_id"`
}

func (s *Server) handleRecall(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	defer func() { s.metrics.ObserveRecall(time.Since(start)) }()
	ctx, span := tracing.Start(r.Context(), "recall")
	defer span.End()
	r = r.WithContext(ctx)
	p, _ := auth.FromContext(r.Context())

	var req recallRequest
	if !s.decodeBody(w, r, &req) {
		return
	}
	if req.TenantID != "" && req.TenantID != p.TenantID {
		writeError(w, r, http.StatusForbidden, "tenant_mismatch", "tenant_id does not match the credential")
		return
	}
	if req.UserID != "" && req.UserID != p.UserID {
		writeError(w, r, http.StatusForbidden, "tenant_mismatch", "user_id does not match the credential")
		return
	}
	ask, err := req.toUseCase()
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	scope := scopeAs(p, req.Scope.AgentID)
	scope.SessionID = sessionUUID(p, req.Scope.AgentID, req.Scope.SessionID)
	scope.ScopeKey = req.Scope.ScopeKey
	if !domain.ValidateScopeKey(scope.ScopeKey) {
		// Checked before the policy lookup, which is keyed by it.
		writeError(w, r, http.StatusBadRequest, "invalid_request",
			"scope.scope_key must be empty or prj_ followed by 16 lowercase hex characters")
		return
	}
	tracing.SetAttributes(span, tracing.Int(tracing.KeyQueryLen, len(req.Query)))
	// Policy is per tenant, narrowed by the project; the request can only narrow
	// it further.
	res, err := s.recall.Recall(ctx, scope, ask, s.policies.ForScope(ctx, p.TenantID, scope.ScopeKey))
	switch {
	case recall.IsInvalidRequest(err):
		writeError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	case err != nil:
		slog.Error("recall failed", "request_id", requestIDFrom(ctx), "error", err)
		writeError(w, r, http.StatusInternalServerError, "internal", "recall failed")
		return
	}
	out := newRecallResponse(res)
	out.TraceID, out.RequestID = res.TraceID, requestIDFrom(ctx)
	tracing.SetAttributes(span, tracing.Int(tracing.KeyItems, len(out.Items)), tracing.Degraded(out.Degraded))
	writeJSON(w, http.StatusOK, out)
}

// sessionUUID resolves the session a client names, the way POST /v1/memories
// does, so a recall belongs to the session of the turns that were written.
func sessionUUID(p auth.Principal, agentID, name string) string {
	if name = strings.TrimSpace(name); name == "" {
		return ""
	}
	return event.HostSessionID(p.TenantID, p.UserID, firstNonEmpty(agentID, p.AgentID, defaultMemoriesAgent), name)
}

// toUseCase parses what only the wire format leaves open.
func (r recallRequest) toUseCase() (recall.Request, error) {
	out := recall.Request{
		Query: r.Query, Kinds: r.Kinds, TopK: r.TopK, Budget: r.BudgetTokens,
		MinConfidence: r.Filters.MinConfidence, Tags: r.Filters.Tags, WithContext: r.IncludeContext,
		TurnID: r.TurnID, RunID: r.RunID,
	}
	if r.Filters.ValidAt != "" {
		at, err := time.Parse(time.RFC3339, r.Filters.ValidAt)
		if err != nil {
			return out, errors.New("filters.valid_at must be an RFC 3339 timestamp")
		}
		out.ValidAt = &at
	}
	return out, nil
}

func newRecallResponse(res recall.Result) recallResponse {
	out := recallResponse{
		Items:    make([]recallItem, 0, len(res.Items)),
		Cache:    cacheInfo{C3: res.Retrieval, C6: res.Semantic, EpochHot: res.EpochHot},
		Degraded: res.Degraded,
	}
	for _, it := range res.Items {
		item := recallItem{
			ID: it.ID, Kind: it.Kind, Content: it.Content, Score: it.Score, Confidence: it.Confidence,
			ValidTo: it.ValidTo, Provenance: provRef{EventIDs: nonNil(it.EventIDs)}, Tokens: it.Tokens,
			Status: it.Status,
		}
		if !it.ValidFrom.IsZero() {
			item.ValidFrom = &it.ValidFrom
		}
		out.Items = append(out.Items, item)
	}
	if c := res.Context; c != nil {
		out.Context = &recallContext{Rendered: c.Rendered, Tokens: c.Tokens}
		for _, b := range c.Blocks {
			out.Context.Blocks = append(out.Context.Blocks, contextBlock{ID: string(b.ID), Tokens: b.Tokens})
		}
		out.Cache.Hint = c.Hint
	}
	return out
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
