package httpserver

import (
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
)

// The timeline reads the caller's journal from the outside in: sessions by time,
// then the turns and runs of a session, then the events of either.

type sessionView struct {
	ID            string     `json:"id"`
	AgentID       string     `json:"agent_id"`
	HostSessionID string     `json:"host_session_id"`
	ParentID      string     `json:"parent_session_id,omitempty"`
	Source        string     `json:"source"`
	Status        string     `json:"status"`
	Model         string     `json:"model,omitempty"`
	LastSeq       int64      `json:"last_seq"`
	StartedAt     time.Time  `json:"started_at"`
	EndedAt       *time.Time `json:"ended_at,omitempty"`
}

func (s *Server) handleSessions(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.FromContext(r.Context())
	q, err := sessionQuery(r.URL.Query())
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	rows, err := s.store.SearchSessions(r.Context(), domain.Scope{TenantID: p.TenantID, UserID: p.UserID}, q)
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "internal", "could not list sessions")
		return
	}
	out := make([]sessionView, 0, len(rows))
	for _, row := range rows {
		out = append(out, sessionView{
			ID: row.ID, AgentID: row.AgentID, HostSessionID: row.HostSessionID,
			ParentID: row.ParentSessionID, Source: row.Source, Status: row.Status, Model: row.Model,
			LastSeq: row.LastSeq, StartedAt: row.StartedAt, EndedAt: row.EndedAt,
		})
	}
	body := map[string]any{"sessions": out, "request_id": requestIDFrom(r.Context())}
	if len(rows) == q.Limit {
		last := rows[len(rows)-1]
		body["next_cursor"] = encodeCursor(domain.SessionCursor{StartedAt: last.StartedAt, ID: last.ID})
	}
	writeJSON(w, http.StatusOK, body)
}

func (s *Server) handleSessionEvents(w http.ResponseWriter, r *http.Request) {
	scope, q, ok := s.timelineRequest(w, r)
	if !ok {
		return
	}
	evs, err := s.store.SessionEvents(r.Context(), scope, q)
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "internal", "could not read the session")
		return
	}
	if evs == nil {
		evs = []event.Event{}
	}
	body := map[string]any{"events": evs, "request_id": requestIDFrom(r.Context())}
	if len(evs) == q.Limit {
		body["next_after_seq"] = *evs[len(evs)-1].Seq
	}
	writeJSON(w, http.StatusOK, body)
}

func (s *Server) handleSessionRuns(w http.ResponseWriter, r *http.Request) {
	scope, q, ok := s.timelineRequest(w, r)
	if !ok {
		return
	}
	runs, err := s.store.SessionRuns(r.Context(), scope, q)
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "internal", "could not read the session")
		return
	}
	if runs == nil {
		runs = []domain.RunSummary{}
	}
	body := map[string]any{"runs": runs, "request_id": requestIDFrom(r.Context())}
	if len(runs) == q.Limit {
		body["next_after_seq"] = runs[len(runs)-1].FirstSeq
	}
	writeJSON(w, http.StatusOK, body)
}

// timelineRequest parses a request for part of one session and checks that the
// session is the caller's. It has answered the request when ok is false.
func (s *Server) timelineRequest(w http.ResponseWriter, r *http.Request) (domain.Scope, domain.TimelineQuery, bool) {
	p, _ := auth.FromContext(r.Context())
	scope := domain.Scope{TenantID: p.TenantID, UserID: p.UserID}
	params := r.URL.Query()
	q := domain.TimelineQuery{
		SessionID: r.PathValue("id"), TurnID: params.Get("turn_id"), RunID: params.Get("run_id"),
		AfterSeq: -1, Limit: pageLimit(params),
	}
	if !domain.IsUUID(q.SessionID) {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "session id must be a UUID")
		return scope, q, false
	}
	if raw := params.Get("after_seq"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < -1 {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "after_seq must be an integer of at least -1")
			return scope, q, false
		}
		q.AfterSeq = n
	}
	if _, err := s.store.GetSession(r.Context(), scope, q.SessionID); errors.Is(err, domain.ErrNotFound) {
		writeError(w, r, http.StatusNotFound, "not_found", "session not found")
		return scope, q, false
	} else if err != nil {
		writeError(w, r, http.StatusInternalServerError, "internal", "could not read the session")
		return scope, q, false
	}
	return scope, q, true
}

func sessionQuery(params url.Values) (domain.SessionQuery, error) {
	q := domain.SessionQuery{
		AgentID: params.Get("agent_id"), HostSessionID: params.Get("host_session_id"), Limit: pageLimit(params),
	}
	for name, dst := range map[string]*time.Time{"from": &q.From, "to": &q.To} {
		raw := params.Get(name)
		if raw == "" {
			continue
		}
		ts, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			return q, errors.New(name + " must be an RFC 3339 time")
		}
		*dst = ts
	}
	if raw := params.Get("cursor"); raw != "" {
		cur, err := decodeCursor(raw)
		if err != nil {
			return q, err
		}
		q.Before = cur
	}
	return q, nil
}

// pageLimit is always set, so a full page can be told from the last one.
func pageLimit(params url.Values) int {
	if n := registryLimit(params.Get("limit")); n > 0 {
		return n
	}
	return 50
}

func encodeCursor(c domain.SessionCursor) string {
	return base64.RawURLEncoding.EncodeToString([]byte(c.StartedAt.UTC().Format(time.RFC3339Nano) + " " + c.ID))
}

func decodeCursor(raw string) (domain.SessionCursor, error) {
	invalid := errors.New("cursor is not one this server returned")
	text, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return domain.SessionCursor{}, invalid
	}
	at, id, _ := strings.Cut(string(text), " ")
	ts, err := time.Parse(time.RFC3339Nano, at)
	if err != nil || !domain.IsUUID(id) {
		return domain.SessionCursor{}, invalid
	}
	return domain.SessionCursor{StartedAt: ts, ID: id}, nil
}
