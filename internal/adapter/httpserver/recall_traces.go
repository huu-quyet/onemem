package httpserver

import (
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/domain"
)

// maxFeedbackItems is above the largest top_k plus the profile, habits, skills
// and procedure one recall can return.
const maxFeedbackItems = 200

type traceView struct {
	TraceID       string              `json:"trace_id"`
	AgentID       string              `json:"agent_id,omitempty"`
	SessionID     string              `json:"session_id,omitempty"`
	TurnID        string              `json:"turn_id,omitempty"`
	RunID         string              `json:"run_id,omitempty"`
	ScopeKey      string              `json:"scope_key,omitempty"`
	Kinds         []string            `json:"kinds"`
	Items         []domain.TracedItem `json:"items"`
	Cache         string              `json:"cache,omitempty"`
	PolicyVersion string              `json:"policy_version"`
	IndexVersion  string              `json:"index_version"`
	Degraded      []string            `json:"degraded,omitempty"`
	LatencyMS     float64             `json:"latency_ms"`
	CreatedAt     time.Time           `json:"created_at"`
	Feedback      []feedbackView      `json:"feedback"`
}

type feedbackView struct {
	ItemID    string    `json:"item_id,omitempty"`
	Verdict   string    `json:"verdict"`
	CreatedAt time.Time `json:"created_at"`
}

func newTraceView(t domain.RecallTrace) traceView {
	out := traceView{
		TraceID: t.ID, AgentID: t.AgentID, SessionID: t.SessionID, TurnID: t.TurnID, RunID: t.RunID,
		ScopeKey: t.ScopeKey, Kinds: t.Kinds, Items: t.Items,
		Cache: t.Cache, PolicyVersion: t.PolicyVersion, IndexVersion: t.IndexVersion, Degraded: t.Degraded,
		LatencyMS: float64(t.Latency.Microseconds()) / 1000, CreatedAt: t.CreatedAt.UTC(),
		Feedback: make([]feedbackView, 0, len(t.Feedback)),
	}
	for _, f := range t.Feedback {
		out.Feedback = append(out.Feedback, feedbackView{ItemID: f.ItemID, Verdict: f.Verdict, CreatedAt: f.CreatedAt.UTC()})
	}
	return out
}

// handleListRecalls pages through the caller's recalls, newest first.
func (s *Server) handleListRecalls(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.FromContext(r.Context())
	params := r.URL.Query()
	q := domain.RecallTraceQuery{
		SessionID: sessionUUID(p, params.Get("agent_id"), params.Get("session_id")), AgentID: params.Get("agent_id"),
		TurnID: params.Get("turn_id"), RunID: params.Get("run_id"),
		Before: params.Get("before"), Limit: pageLimit(params),
	}
	if q.Before != "" && uuid.Validate(q.Before) != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "before must be the trace_id of a recall")
		return
	}
	s.recall.Traces.Flush(r.Context())
	rows, err := s.store.RecallTraces(r.Context(), scopeOf(p), q)
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "internal", "could not read recalls")
		return
	}
	views := make([]traceView, 0, len(rows))
	for _, t := range rows {
		views = append(views, newTraceView(t))
	}
	out := map[string]any{"recalls": views, "request_id": requestIDFrom(r.Context())}
	if len(rows) == q.Limit {
		out["next_before"] = rows[len(rows)-1].ID
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleGetRecall(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.FromContext(r.Context())
	id := r.PathValue("id")
	if uuid.Validate(id) != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "the recall id must be a trace_id")
		return
	}
	s.recall.Traces.Flush(r.Context())
	t, err := s.store.RecallTrace(r.Context(), scopeOf(p), id)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		writeError(w, r, http.StatusNotFound, "not_found", "recall not found")
	case err != nil:
		writeError(w, r, http.StatusInternalServerError, "internal", "could not read the recall")
	default:
		writeJSON(w, http.StatusOK, map[string]any{"recall": newTraceView(t), "request_id": requestIDFrom(r.Context())})
	}
}

type feedbackRequest struct {
	TraceID string   `json:"trace_id"`
	ItemIDs []string `json:"item_ids"`
	Verdict string   `json:"verdict"`
}

// handleFeedback stores a verdict on what one recall returned. It changes no
// ranking: the verdicts are evidence for whoever tunes it.
func (s *Server) handleFeedback(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.FromContext(r.Context())
	var req feedbackRequest
	if !s.decodeBody(w, r, &req) {
		return
	}
	switch {
	case uuid.Validate(req.TraceID) != nil:
		writeError(w, r, http.StatusBadRequest, "invalid_request", "trace_id must be the trace_id of a recall")
		return
	case !domain.ValidRecallVerdict(req.Verdict):
		writeError(w, r, http.StatusBadRequest, "invalid_request", "verdict must be useful, irrelevant, wrong or outdated")
		return
	case len(req.ItemIDs) > maxFeedbackItems:
		writeError(w, r, http.StatusBadRequest, "invalid_request", "too many item_ids")
		return
	}
	// The feedback can arrive before the trace is written. Another replica may
	// still hold it, so its 404 is worth one retry.
	s.recall.Traces.Flush(r.Context())
	err := s.store.SaveRecallFeedback(r.Context(), scopeOf(p), req.TraceID, req.ItemIDs, req.Verdict)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		writeError(w, r, http.StatusNotFound, "not_found", "recall not found; it may not be stored yet, or it is older than the retention")
	case errors.Is(err, domain.ErrItemNotInRecall):
		writeError(w, r, http.StatusBadRequest, "invalid_request", "item_ids names an item this recall did not return")
	case err != nil:
		writeError(w, r, http.StatusInternalServerError, "internal", "could not store the feedback")
	default:
		writeJSON(w, http.StatusOK, map[string]any{"trace_id": req.TraceID, "request_id": requestIDFrom(r.Context())})
	}
}
