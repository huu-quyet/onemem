package httpserver

import (
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/domain"
)

const (
	defaultExploreDepth = 2
	defaultExploreLimit = 20
)

type exploreRequest struct {
	About         string     `json:"about"`
	Depth         int        `json:"depth"`
	Limit         int        `json:"limit"`
	MinConfidence float64    `json:"min_confidence"`
	ValidAt       *time.Time `json:"valid_at"`
	ScopeKey      string     `json:"scope_key"`
}

type linkedFactView struct {
	ID         string    `json:"id"`
	Kind       string    `json:"kind"`
	Content    string    `json:"content"`
	Subject    string    `json:"subject,omitempty"`
	Relation   string    `json:"relation,omitempty"`
	Object     string    `json:"object,omitempty"`
	Step       int       `json:"step"`
	Via        string    `json:"via"`
	Replaces   string    `json:"replaces,omitempty"`
	Confidence float64   `json:"confidence"`
	ValidFrom  time.Time `json:"valid_from"`
	EventIDs   []string  `json:"event_ids,omitempty"`
}

// handleExplore answers how things are connected: it starts at the names in the
// question and follows the names that facts share. The question is in the body, so
// that it does not end up in the access logs of a proxy.
func (s *Server) handleExplore(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.FromContext(r.Context())
	req := exploreRequest{Depth: defaultExploreDepth, Limit: defaultExploreLimit}
	if !s.decodeBody(w, r, &req) {
		return
	}
	invalid := func(message string) { writeError(w, r, http.StatusBadRequest, "invalid_request", message) }
	switch {
	case strings.TrimSpace(req.About) == "":
		invalid("about is required")
		return
	case strings.ContainsRune(req.About, 0): // PostgreSQL text cannot hold it
		invalid("about must not contain a NUL byte")
		return
	case utf8.RuneCountInString(req.About) > domain.MaxWalkAbout:
		invalid("about must have at most 500 characters: name the people, projects or things")
		return
	case req.Depth < 1 || req.Depth > domain.MaxWalkDepth:
		invalid("depth must be between 1 and 3")
		return
	case req.Limit < 1 || req.Limit > domain.MaxWalkLimit:
		invalid("limit must be between 1 and 50")
		return
	case req.MinConfidence < 0 || req.MinConfidence > 1:
		invalid("min_confidence must be between 0 and 1")
		return
	case !domain.ValidateScopeKey(req.ScopeKey):
		invalid("scope_key must be empty or prj_ followed by 16 lowercase hex characters")
		return
	}
	scope := scopeOf(p)
	scope.ScopeKey = req.ScopeKey
	facts, err := s.store.WalkFacts(r.Context(), scope, domain.WalkQuery{
		About: req.About, Depth: req.Depth, Limit: req.Limit, MinConfidence: req.MinConfidence, ValidAt: req.ValidAt,
	})
	if errors.Is(err, domain.ErrTooSlow) {
		// Not a 503: clients resend those, and the same question would take as long again.
		invalid("this took too long: name fewer things")
		return
	}
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "internal", "could not follow the facts")
		return
	}
	out := make([]linkedFactView, 0, len(facts))
	for _, f := range facts {
		out = append(out, linkedFactView{
			ID: f.ID, Kind: f.Kind, Content: f.Statement, Subject: f.Subject, Relation: f.Predicate, Object: f.Object,
			Step: f.Step, Via: f.Via, Replaces: f.Replaces, Confidence: f.Confidence, ValidFrom: f.ValidFrom, EventIDs: f.SourceEventIDs,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"facts": out, "request_id": requestIDFrom(r.Context())})
}
