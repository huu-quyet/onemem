package httpserver

import (
	"net/http"
	"strconv"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/domain"
)

type habitView struct {
	Kind    string   `json:"kind"`
	Type    string   `json:"type,omitempty"`
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Aliases []string `json:"aliases,omitempty"`
	// Count is the number of turns that used the entity.
	Count    int       `json:"count"`
	LastSeen time.Time `json:"last_seen"`
}

// handleHabits returns the counts behind the habit summaries, so a host can rank
// its own candidates. The hub never chooses for it.
func (s *Server) handleHabits(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.FromContext(r.Context())
	params := r.URL.Query()
	scope := scopeAs(p, "")
	scope.ScopeKey = params.Get("scope_key")
	if !domain.ValidateScopeKey(scope.ScopeKey) {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "scope_key must be empty or prj_ followed by 16 lowercase hex characters")
		return
	}
	q := domain.HabitQuery{
		Kind: params.Get("kind"), Type: params.Get("type"), AgentID: params.Get("agent_id"), PerKind: pageLimit(params),
	}
	if raw := params.Get("since"); raw != "" {
		since, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "since must be an RFC 3339 time")
			return
		}
		q.Since = &since
	}
	if raw := params.Get("min_count"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "min_count must be a positive integer")
			return
		}
		q.MinCount = n
	}
	rows, err := s.store.Habits(r.Context(), scope, q)
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "internal", "could not read habits")
		return
	}
	out := make([]habitView, 0, len(rows))
	for _, h := range rows {
		out = append(out, habitView{
			Kind: h.Kind, Type: h.Type, ID: h.EntityID, Name: h.Name, Aliases: h.Aliases, Count: h.Count, LastSeen: h.LastSeen,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"habits": out, "request_id": requestIDFrom(r.Context())})
}
