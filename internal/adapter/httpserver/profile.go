package httpserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/tokens"
	"github.com/huu-quyet/onemem/internal/usecase/memory"
)

// maxProfileTokens is the hard ceiling for one rendered profile. The policy's
// profile block budget is usually far smaller; this only stops a pathological
// document before it reaches the store.
const maxProfileTokens = 8000

// maxProfileSources is the store's limit on cited events.
const maxProfileSources = 128

type profileView struct {
	ID             string    `json:"id"`
	Version        int       `json:"version"`
	Content        any       `json:"content"`
	Rendered       string    `json:"rendered"`
	TokenCount     int       `json:"token_count"`
	SourceEventIDs []string  `json:"source_event_ids"`
	UpdatedAt      time.Time `json:"updated_at"`
}

type profilePutRequest struct {
	AgentID string `json:"agent_id"`
	// Content is the typed profile document. It must be a JSON object.
	Content json.RawMessage `json:"content"`
	// Rendered overrides the server's canonical rendering. Provenance and token
	// count stay server-computed.
	Rendered       string   `json:"rendered"`
	SourceEventIDs []string `json:"source_event_ids"`
	TenantID       string   `json:"tenant_id"`
	UserID         string   `json:"user_id"`
}

func (s *Server) handleGetProfile(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok {
		writeError(w, r, http.StatusUnauthorized, "unauthenticated", "missing principal")
		return
	}
	agentID, err := profileAgent(r.URL.Query().Get("agent_id"), p)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	profile, found, err := s.store.ActiveProfile(r.Context(), scopeAs(p, agentID))
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "internal", "profile read failed")
		return
	}
	if !found {
		writeError(w, r, http.StatusNotFound, "profile_not_found", "no active profile for this user and agent")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"profile":    profileFromStore(profile),
		"request_id": requestIDFrom(r.Context()),
	})
}

func (s *Server) handlePutProfile(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok {
		writeError(w, r, http.StatusUnauthorized, "unauthenticated", "missing principal")
		return
	}
	var body profilePutRequest
	if !s.decodeBody(w, r, &body) {
		return
	}
	if body.TenantID != "" && body.TenantID != p.TenantID {
		writeError(w, r, http.StatusForbidden, "tenant_mismatch", "tenant_id does not match the credential")
		return
	}
	if body.UserID != "" && body.UserID != p.UserID {
		writeError(w, r, http.StatusForbidden, "tenant_mismatch", "user_id does not match the credential")
		return
	}
	agentID, err := profileAgent(body.AgentID, p)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	content := bytes.TrimSpace(body.Content)
	if len(content) == 0 || content[0] != '{' || !json.Valid(content) {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "content must be a JSON object")
		return
	}
	rendered := body.Rendered
	if rendered == "" {
		rendered = memory.RenderProfile(content)
	}
	if n := tokens.Estimate(rendered); n > maxProfileTokens {
		writeError(w, r, http.StatusRequestEntityTooLarge, "payload_too_large", "profile is too large")
		return
	}

	if len(body.SourceEventIDs) > maxProfileSources {
		writeError(w, r, http.StatusBadRequest, "invalid_request",
			fmt.Sprintf("source_event_ids holds at most %d ids", maxProfileSources))
		return
	}
	if err := validateEventIDs(body.SourceEventIDs); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	profile, err := s.store.PutProfile(r.Context(), scopeAs(p, agentID), domain.ProfileInput{
		Content:        content,
		Rendered:       rendered,
		SourceEventIDs: body.SourceEventIDs,
	})
	if err != nil {
		switch {
		case errors.Is(err, domain.ErrNotFound):
			writeError(w, r, http.StatusNotFound, "not_found", "user not found")
		case errors.Is(err, domain.ErrForgottenSource):
			writeError(w, r, http.StatusConflict, "forgotten_source", "a source event was forgotten; build the profile again without it")
		default:
			slog.Error("put profile", "request_id", requestIDFrom(r.Context()), "err", err)
			writeError(w, r, http.StatusInternalServerError, "internal", "could not store the profile")
		}
		return
	}
	s.audit(r, p, "profile.put", "profile", profile.ID, map[string]any{"version": profile.Version})
	writeJSON(w, http.StatusOK, map[string]any{
		"profile":    profileFromStore(profile),
		"request_id": requestIDFrom(r.Context()),
	})
}

// profileAgent resolves which agent's profile the request addresses. A
// user-level credential may name any agent, but never another user: the store
// read stays scoped to the authenticated user.
func profileAgent(requested string, p auth.Principal) (string, error) {
	if requested == "" {
		return p.AgentID, nil
	}
	if len(requested) > 128 {
		return "", errors.New("agent_id is too long")
	}
	if p.AgentID != "" && requested != p.AgentID {
		return "", errors.New("agent_id does not match the credential")
	}
	return requested, nil
}

func profileFromStore(p domain.Profile) profileView {
	var content any
	if len(p.Content) > 0 {
		_ = json.Unmarshal(p.Content, &content)
	}
	if content == nil {
		content = map[string]any{}
	}
	return profileView{
		ID:             p.ID,
		Version:        p.Version,
		Content:        content,
		Rendered:       p.Rendered,
		TokenCount:     p.TokenCount,
		SourceEventIDs: nonNil(p.SourceEventIDs),
		UpdatedAt:      p.UpdatedAt,
	}
}
