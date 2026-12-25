package httpserver

import (
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/domain"
)

const (
	maxListedIDs = 200
	maxListText  = 500
)

// memoryStatuses are the values of status by kind. Lessons have none.
var memoryStatuses = map[string][]string{
	domain.ListFacts:      {"current", "past"},
	domain.ListDecisions:  {"proposed", "accepted", "rejected", "superseded"},
	domain.ListLessons:    {},
	domain.ListCandidates: {"pending", "accepted", "rejected", "merged"},
}

type storedMemoryView struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind"`
	Status     string     `json:"status"`
	Content    string     `json:"content"`
	Subject    string     `json:"subject,omitempty"`
	Relation   string     `json:"relation,omitempty"`
	Object     string     `json:"object,omitempty"`
	Topic      string     `json:"topic,omitempty"`
	Rationale  string     `json:"rationale,omitempty"`
	Mistake    string     `json:"mistake,omitempty"`
	Guard      string     `json:"guard,omitempty"`
	Replaces   string     `json:"replaces,omitempty"`
	ScopeKey   string     `json:"scope_key,omitempty"`
	Confidence float64    `json:"confidence"`
	EventIDs   []string   `json:"event_ids,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	ValidFrom  *time.Time `json:"valid_from,omitempty"`
	ValidTo    *time.Time `json:"valid_to,omitempty"`
}

// handleListMemories pages through what is stored, unlike recall, which ranks what
// matters for a question.
func (s *Server) handleListMemories(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.FromContext(r.Context())
	params := r.URL.Query()
	invalid := func(message string) { writeError(w, r, http.StatusBadRequest, "invalid_request", message) }
	q := domain.MemoryQuery{
		Kind: params.Get("kind"), Status: params.Get("status"), Text: strings.TrimSpace(params.Get("q")),
		SessionID: params.Get("session_id"), TurnID: params.Get("turn_id"), Limit: pageLimit(params),
	}
	if q.Kind == "" {
		q.Kind = domain.ListFacts
	}
	statuses, ok := memoryStatuses[q.Kind]
	if !ok {
		invalid("kind must be fact, decision, lesson or candidate")
		return
	}
	if q.Status != "" && !slices.Contains(statuses, q.Status) {
		invalid("this kind has no status " + q.Status)
		return
	}
	if raw := params.Get("ids"); raw != "" {
		q.IDs = strings.Split(raw, ",")
		if len(q.IDs) > maxListedIDs || slices.ContainsFunc(q.IDs, func(id string) bool { return !domain.IsUUID(id) }) {
			invalid("ids must be at most 200 UUIDs separated by commas")
			return
		}
	}
	if q.SessionID != "" && !domain.IsUUID(q.SessionID) {
		invalid("session_id must be a UUID")
		return
	}
	for _, text := range []string{q.Text, q.TurnID} {
		if len(text) > maxListText || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
			invalid("q and turn_id must be text of at most 500 bytes")
			return
		}
	}
	if q.TurnID != "" && q.SessionID == "" {
		invalid("turn_id needs session_id")
		return
	}
	if raw := params.Get("cursor"); raw != "" {
		cursor, err := decodeCursor(raw)
		if err != nil {
			invalid(err.Error())
			return
		}
		q.Before = cursor
	}
	rows, err := s.store.ListMemories(r.Context(), scopeAs(p, ""), q)
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "internal", "could not list memory")
		return
	}
	out := make([]storedMemoryView, 0, len(rows))
	for _, m := range rows {
		out = append(out, storedMemoryView{
			ID: m.ID, Kind: q.Kind, Status: m.Status, Content: m.Content, Subject: m.Subject, Relation: m.Relation, Object: m.Object,
			Topic: m.Topic, Rationale: m.Rationale, Mistake: m.Mistake, Guard: m.Guard, Replaces: m.Replaces, ScopeKey: m.ScopeKey,
			Confidence: m.Confidence, EventIDs: m.EventIDs, CreatedAt: m.CreatedAt, ValidFrom: m.ValidFrom, ValidTo: m.ValidTo,
		})
	}
	body := map[string]any{"memories": out, "request_id": requestIDFrom(r.Context())}
	if len(rows) == q.Limit {
		last := rows[len(rows)-1]
		body["next_cursor"] = encodeCursor(domain.SessionCursor{StartedAt: last.CreatedAt, ID: last.ID})
	}
	writeJSON(w, http.StatusOK, body)
}

type agentView struct {
	AgentID    string    `json:"agent_id"`
	Sessions   int64     `json:"sessions"`
	Events     int64     `json:"events"`
	LastActive time.Time `json:"last_active"`
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.FromContext(r.Context())
	o, err := s.store.MemoryOverview(r.Context(), scopeAs(p, ""))
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "internal", "could not count memory")
		return
	}
	agents := make([]agentView, 0, len(o.Agents))
	for _, a := range o.Agents {
		agents = append(agents, agentView(a))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"facts": o.Facts, "pending_candidates": o.PendingCandidates, "decisions": o.Decisions, "lessons": o.Lessons,
		"recalls": o.Recalls, "agents": agents, "request_id": requestIDFrom(r.Context()),
	})
}
