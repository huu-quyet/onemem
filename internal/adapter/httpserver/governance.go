package httpserver

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/usecase/memory"
)

type forgetRequest struct {
	Selector struct {
		EventIDs  []string `json:"event_ids"`
		FactIDs   []string `json:"fact_ids"`
		SessionID string   `json:"session_id"`
		// Query forgets facts whose statements match a semantic query. It is
		// preview-only unless the caller sets dry_run=false.
		Query string `json:"query"`
		// Before forgets facts created before an RFC 3339 instant, except rows
		// under legal hold.
		Before string `json:"before"`
	} `json:"selector"`
	Reason string `json:"reason"`
	// DryRun is a pointer so "unset" is distinguishable from false: the query
	// selector previews by default, the explicit id/session selectors do not.
	DryRun *bool `json:"dry_run"`
}

func (h *forgetRequest) wantsDryRun(querySelector bool) bool {
	if h.DryRun != nil {
		return *h.DryRun
	}
	return querySelector
}

func (s *Server) handleForget(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok {
		writeError(w, r, http.StatusUnauthorized, "unauthenticated", "missing principal")
		return
	}
	var body forgetRequest
	if !s.decodeBody(w, r, &body) {
		return
	}
	sel := domain.ForgetSelector{
		EventIDs:  body.Selector.EventIDs,
		FactIDs:   body.Selector.FactIDs,
		SessionID: body.Selector.SessionID,
		Query:     body.Selector.Query,
	}
	if body.Selector.Before != "" {
		before, err := time.Parse(time.RFC3339, body.Selector.Before)
		if err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "selector.before must be an RFC 3339 timestamp")
			return
		}
		sel.Before = &before
	}
	dryRun := body.wantsDryRun(sel.Query != "")
	// A trace written after the forget would name what was just forgotten.
	s.recall.Traces.Flush(r.Context())
	res, err := s.store.Forget(r.Context(), scopeOf(p), sel, dryRun)
	if err != nil {
		switch {
		case errors.Is(err, domain.ErrNotFound):
			writeError(w, r, http.StatusNotFound, "not_found", "session not found")
		case errors.Is(err, domain.ErrBadSelector):
			writeError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		default:
			slog.Error("forget", "err", err)
			writeError(w, r, http.StatusInternalServerError, "internal", "forget failed")
		}
		return
	}
	// The epoch bump inside Forget already makes stale entries unreachable; the
	// physical purge is best effort. A failed purge is reported as pending so the
	// client knows the epoch is safe but the bytes are still on disk.
	purged, pending := false, false
	if !dryRun && s.cache != nil {
		if _, err := s.cache.DeletePrefix(r.Context(), "t:"+p.TenantID+":"); err != nil {
			pending = true
		} else {
			purged = true
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"receipt_id":    res.ReceiptID,
		"tombstones":    res.Tombstones,
		"facts_closed":  res.FactsClosed,
		"candidates":    res.Candidates,
		"cache_purged":  purged,
		"purge_pending": pending,
		"dry_run":       dryRun,
		"request_id":    requestIDFrom(r.Context()),
	})
}

type compactRequest struct {
	SessionID    string `json:"session_id"`
	TargetTokens int    `json:"target_tokens"`
	// Mode is "summary" (default, model or heuristic) or "truncate" (drop the
	// oldest history without a summary). Both stay append-only.
	Mode string `json:"mode"`
}

func (s *Server) handleCompact(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok {
		writeError(w, r, http.StatusUnauthorized, "unauthenticated", "missing principal")
		return
	}
	var body compactRequest
	if !s.decodeBody(w, r, &body) {
		return
	}
	if body.SessionID == "" {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "session_id is required")
		return
	}

	if body.TargetTokens < memory.MinTargetTokens || body.TargetTokens > memory.MaxTargetTokens {
		writeError(w, r, http.StatusBadRequest, "invalid_request", fmt.Sprintf("target_tokens must be %d..%d", memory.MinTargetTokens, memory.MaxTargetTokens))
		return
	}

	resolved := s.policies.For(r.Context(), p.TenantID)
	var res memory.CompactResult
	var err error
	switch body.Mode {
	case "", "summary":
		if resolved.Policy.Compaction.Mode == "off" {
			writeError(w, r, http.StatusConflict, "compaction_disabled", "compaction is disabled by policy")
			return
		}
		// hub mode uses the configured model when there is one; host mode leaves
		// summarization to the client and only keeps the heuristic here.
		if resolved.Policy.Compaction.Mode == "hub" {
			// The tenant policy may name a profile (or opt out with "none").
			var degrade string
			summ, degrade := memory.ForPolicy(s.summarizer, resolved.Policy)
			if degrade == "" {
				// A model-backed summary never runs inline: accept the request,
				// finish it on the background queue, and let the client poll.
				jobID, ok := s.compactions.Submit(s.store, scopeOf(p), body.SessionID, body.TargetTokens, summ)
				if !ok {
					w.Header().Set("Retry-After", "30")
					writeError(w, r, http.StatusTooManyRequests, "rate_limited", "too many compactions are waiting")
					return
				}
				writeJSON(w, http.StatusAccepted, map[string]any{
					"job_id":     jobID,
					"status":     string(compactionRunning),
					"strategy":   "hub",
					"poll":       "/v1/compact/jobs/" + jobID,
					"request_id": requestIDFrom(r.Context()),
				})
				return
			}
			// hub promised a model-written summary and no model is configured:
			// fall back to the heuristic synchronously and say so.
			res, err = memory.CompactWith(r.Context(), s.store, scopeOf(p), body.SessionID, body.TargetTokens, memory.Heuristic{})
			s.metrics.HeuristicFallback("summary")
			res.Degraded = append(res.Degraded, "no_summary_model")
			break
		}
		// host mode: the hub keeps only the heuristic summary.
		res, err = memory.CompactWith(r.Context(), s.store, scopeOf(p), body.SessionID, body.TargetTokens, memory.Heuristic{})
	case "truncate":
		res, err = memory.Truncate(r.Context(), s.store, scopeOf(p), body.SessionID, body.TargetTokens)
	default:
		writeError(w, r, http.StatusBadRequest, "invalid_request", "mode must be \"summary\" or \"truncate\"")
		return
	}
	if err != nil {
		switch {
		case errors.Is(err, domain.ErrNotFound):
			writeError(w, r, http.StatusNotFound, "not_found", "session not found")
		default:
			slog.Error("compact failed", "request_id", requestIDFrom(r.Context()), "err", err)
			writeError(w, r, http.StatusInternalServerError, "internal", "could not compact the session")
		}
		return
	}
	if res.Degraded == nil {
		res.Degraded = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"summary":        res.Summary,
		"generation":     res.Generation,
		"tokens":         res.Tokens,
		"strategy":       res.Strategy,
		"model":          res.Model,
		"prompt_version": res.PromptVersion,
		"degraded":       res.Degraded,
		"event_range": map[string]int64{
			"from_seq": res.FromSeq,
			"to_seq":   res.ToSeq,
		},
		"cache_epoch_cold": res.EpochCold,
		"request_id":       requestIDFrom(r.Context()),
	})
}

// scopeOf is the only place that turns a principal into a store scope, so no
// handler can leave out a part of the identity.
func scopeOf(p auth.Principal) domain.Scope {
	return domain.Scope{TenantID: p.TenantID, UserID: p.UserID, AgentID: p.AgentID, ServiceID: p.ServiceID, Groups: p.Groups}
}

// scopeAs is scopeOf for the agent a request names; empty means any agent.
func scopeAs(p auth.Principal, agentID string) domain.Scope {
	scope := scopeOf(p)
	scope.AgentID = agentID
	return scope
}

// handleCompactionJob reports one background hub compaction. A client that got
// 202 from POST /v1/compact polls here until status is done or failed.
func (s *Server) handleCompactionJob(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok {
		writeError(w, r, http.StatusUnauthorized, "unauthenticated", "missing principal")
		return
	}
	job, found := s.compactions.Get(scopeOf(p), r.PathValue("id"))
	if !found {
		writeError(w, r, http.StatusNotFound, "not_found", "compaction job not found")
		return
	}
	out := map[string]any{
		"job_id":     job.ID,
		"session_id": job.SessionID,
		"status":     string(job.Status),
		"created_at": job.CreatedAt.UTC().Format(time.RFC3339Nano),
		"request_id": requestIDFrom(r.Context()),
	}
	switch job.Status {
	case compactionDone:
		if job.Degraded == nil {
			job.Degraded = []string{}
		}
		out["generation"] = job.Generation
		out["tokens"] = job.Tokens
		out["strategy"] = job.Strategy
		out["model"] = job.Model
		out["prompt_version"] = job.PromptVersion
		out["degraded"] = job.Degraded
	case compactionFailed:
		out["error"] = job.Error
	}
	writeJSON(w, http.StatusOK, out)
}
