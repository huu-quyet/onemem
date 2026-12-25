package httpserver

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/usecase/memory"
)

// Registry write limits. The database enforces the same caps; checking here
// turns a constraint violation into a 400 instead of a 500.
const (
	maxRegistryNameRunes = 128
	maxRegistryTextRunes = 4000
	maxRegistryTags      = 32
	maxRegistryAgents    = 16
	maxRegistryDomains   = 16
	maxRegistrySteps     = 64
	maxRegistryGuards    = 32
	maxRegistryBranches  = 64
)

type skillView struct {
	ID             string          `json:"id"`
	Owner          string          `json:"owner"`
	OwnerAgentID   string          `json:"owner_agent_id,omitempty"`
	OwnerGroup     string          `json:"owner_group,omitempty"`
	Name           string          `json:"name"`
	Version        int             `json:"version"`
	Description    string          `json:"description"`
	WhenToUse      string          `json:"when_to_use"`
	Content        string          `json:"content,omitempty"`
	ContentRef     json.RawMessage `json:"content_ref,omitempty"`
	Tags           []string        `json:"tags"`
	AgentIDs       []string        `json:"agent_ids"`
	Domains        []string        `json:"domains"`
	Status         string          `json:"status"`
	SupersedesID   string          `json:"supersedes_id,omitempty"`
	SourceEventIDs []string        `json:"source_event_ids"`
	EmbeddingModel string          `json:"embedding_model,omitempty"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
}

type skillRequest struct {
	AgentID        string          `json:"agent_id"`
	Owner          string          `json:"owner"`
	OwnerGroup     string          `json:"owner_group"`
	Name           string          `json:"name"`
	Description    string          `json:"description"`
	WhenToUse      string          `json:"when_to_use"`
	Content        string          `json:"content"`
	ContentRef     json.RawMessage `json:"content_ref"`
	Tags           []string        `json:"tags"`
	AgentIDs       []string        `json:"agent_ids"`
	Domains        []string        `json:"domains"`
	Status         string          `json:"status"`
	SourceEventIDs []string        `json:"source_event_ids"`
	TenantID       string          `json:"tenant_id"`
	UserID         string          `json:"user_id"`
}

type registryPromoteRequest struct {
	AgentID  string `json:"agent_id"`
	Confirm  bool   `json:"confirm"`
	TenantID string `json:"tenant_id"`
	UserID   string `json:"user_id"`
}

func (s *Server) handleCreateSkill(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok {
		writeError(w, r, http.StatusUnauthorized, "unauthenticated", "missing principal")
		return
	}
	var body skillRequest
	if !s.decodeBody(w, r, &body) {
		return
	}
	if !registryTenantOK(w, r, p.TenantID, p.UserID, body.TenantID, body.UserID) {
		return
	}
	agentID, err := profileAgent(body.AgentID, p)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if err := validateSkillRequest(body); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	owner, err := domain.NewOwner(body.Owner, agentID, body.OwnerGroup)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	skill, err := s.store.PutSkill(r.Context(), registryScope(p, agentID), domain.SkillInput{
		Owner:          owner,
		Name:           strings.TrimSpace(body.Name),
		Description:    body.Description,
		WhenToUse:      body.WhenToUse,
		Content:        body.Content,
		ContentRef:     body.ContentRef,
		Tags:           body.Tags,
		AgentIDs:       body.AgentIDs,
		Domains:        body.Domains,
		Status:         body.Status,
		SourceEventIDs: body.SourceEventIDs,
	})
	if err != nil {
		writeRegistryError(w, r, err, "skill")
		return
	}
	s.registryChanged(r, p)
	s.audit(r, p, "skill.create", "skill", skill.ID, registryDetail(skill.Name, skill.Version, skill.Status, skill.Owner))
	writeJSON(w, http.StatusCreated, map[string]any{
		"skill":      skillFromStore(skill, true),
		"request_id": requestIDFrom(r.Context()),
	})
}

func (s *Server) handleListSkills(w http.ResponseWriter, r *http.Request) {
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
	q := domain.RegistryQuery{
		Name:     strings.TrimSpace(r.URL.Query().Get("name")),
		Statuses: splitRegistryCSV(r.URL.Query().Get("status")),
		AgentID:  agentID,
		Domains:  splitRegistryCSV(r.URL.Query().Get("domains")),
		Limit:    registryLimit(r.URL.Query().Get("limit")),
	}
	skills, err := s.store.ListSkills(r.Context(), scopeAs(p, agentID), q)
	if err != nil {
		writeRegistryError(w, r, err, "skill")
		return
	}
	views := make([]skillView, 0, len(skills))
	for _, skill := range skills {
		views = append(views, skillFromStore(skill, false))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"skills":     views,
		"request_id": requestIDFrom(r.Context()),
	})
}

func (s *Server) handleGetSkill(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok {
		writeError(w, r, http.StatusUnauthorized, "unauthenticated", "missing principal")
		return
	}
	id := r.PathValue("id")
	if !domain.IsUUID(id) {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "skill id must be a UUID")
		return
	}
	agentID, err := profileAgent(r.URL.Query().Get("agent_id"), p)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	skill, err := s.store.SkillByID(r.Context(), scopeAs(p, agentID), id)
	if err != nil {
		writeRegistryError(w, r, err, "skill")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"skill":      skillFromStore(skill, true),
		"request_id": requestIDFrom(r.Context()),
	})
}

func (s *Server) handlePromoteSkill(w http.ResponseWriter, r *http.Request) {
	s.promoteOrRetire(w, r, true)
}

func (s *Server) handleDeprecateSkill(w http.ResponseWriter, r *http.Request) {
	s.promoteOrRetire(w, r, false)
}

// promoteOrRetire activates or retires one skill version. A promotion needs the
// confirmation flag: no request may make a skill active by accident.
func (s *Server) promoteOrRetire(w http.ResponseWriter, r *http.Request, promote bool) {
	p, ok := auth.FromContext(r.Context())
	if !ok {
		writeError(w, r, http.StatusUnauthorized, "unauthenticated", "missing principal")
		return
	}
	id := r.PathValue("id")
	if !domain.IsUUID(id) {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "skill id must be a UUID")
		return
	}
	var body registryPromoteRequest
	if !s.decodeBody(w, r, &body) {
		return
	}
	if !registryTenantOK(w, r, p.TenantID, p.UserID, body.TenantID, body.UserID) {
		return
	}
	agentID, err := profileAgent(body.AgentID, p)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	scope := registryScope(p, agentID)
	registry := memory.Registry{Store: s.store}

	var skill domain.Skill
	if promote {
		skill, err = registry.PromoteSkill(r.Context(), scope, id, body.Confirm)
	} else {
		skill, err = registry.DeprecateSkill(r.Context(), scope, id)
	}
	if err != nil {
		writeRegistryError(w, r, err, "skill")
		return
	}
	s.registryChanged(r, p)
	action := "skill.deprecate"
	if promote {
		action = "skill.promote"
	}
	s.audit(r, p, action, "skill", skill.ID, registryDetail(skill.Name, skill.Version, skill.Status, skill.Owner))
	writeJSON(w, http.StatusOK, map[string]any{
		"skill":      skillFromStore(skill, false),
		"request_id": requestIDFrom(r.Context()),
	})
}

func validateSkillRequest(body skillRequest) error {
	if err := validateRegistryName(body.Name); err != nil {
		return err
	}
	if strings.TrimSpace(body.Description) == "" {
		return errors.New("description is required")
	}
	if strings.TrimSpace(body.WhenToUse) == "" {
		return errors.New("when_to_use is required")
	}
	if strings.TrimSpace(body.Content) == "" {
		return errors.New("content is required")
	}
	if len([]rune(body.Description)) > maxRegistryTextRunes {
		return errors.New("description is too long")
	}
	if len([]rune(body.WhenToUse)) > maxRegistryTextRunes {
		return errors.New("when_to_use is too long")
	}
	if err := validateRegistryStatus(body.Status); err != nil {
		return err
	}
	if len(body.Tags) > maxRegistryTags {
		return errors.New("too many tags")
	}
	if len(body.AgentIDs) > maxRegistryAgents {
		return errors.New("too many agent_ids")
	}
	if len(body.Domains) > maxRegistryDomains {
		return errors.New("too many domains")
	}
	return nil
}

func validateRegistryName(name string) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("name is required")
	}
	if len([]rune(name)) > maxRegistryNameRunes {
		return errors.New("name is too long")
	}
	return nil
}

// validateRegistryStatus accepts only the states a client may create. Active is
// reachable exclusively through the promote endpoints.
func validateRegistryStatus(status string) error {
	switch status {
	case "", domain.RegistryDraft, domain.RegistryShadow:
		return nil
	default:
		return errors.New("status must be draft or shadow; active needs an explicit promotion")
	}
}

func skillFromStore(s domain.Skill, withContent bool) skillView {
	view := skillView{
		ID:             s.ID,
		Owner:          s.Owner.Kind,
		OwnerAgentID:   s.Owner.AgentID,
		OwnerGroup:     s.Owner.GroupRef,
		Name:           s.Name,
		Version:        s.Version,
		Description:    s.Description,
		WhenToUse:      s.WhenToUse,
		Tags:           nonNil(s.Tags),
		AgentIDs:       nonNil(s.AgentIDs),
		Domains:        nonNil(s.Domains),
		Status:         s.Status,
		SupersedesID:   s.SupersedesID,
		SourceEventIDs: nonNil(s.SourceEventIDs),
		EmbeddingModel: s.EmbeddingModel,
		CreatedAt:      s.CreatedAt,
		UpdatedAt:      s.UpdatedAt,
	}
	if withContent {
		view.Content = s.Content
		if len(s.ContentRef) > 0 {
			view.ContentRef = json.RawMessage(s.ContentRef)
		}
	}
	return view
}

func registryTenantOK(w http.ResponseWriter, r *http.Request, tenantID, userID, bodyTenant, bodyUser string) bool {
	if bodyTenant != "" && bodyTenant != tenantID {
		writeError(w, r, http.StatusForbidden, "tenant_mismatch", "tenant_id does not match the credential")
		return false
	}
	if bodyUser != "" && bodyUser != userID {
		writeError(w, r, http.StatusForbidden, "tenant_mismatch", "user_id does not match the credential")
		return false
	}
	return true
}

// writeRegistryError maps store and registry errors to the API error codes.
func writeRegistryError(w http.ResponseWriter, r *http.Request, err error, kind string) {
	switch {
	case errors.Is(err, domain.ErrNotFound):
		writeError(w, r, http.StatusNotFound, kind+"_not_found", "no "+kind+" with that id")
	case errors.Is(err, domain.ErrGroupNotFound):
		writeError(w, r, http.StatusNotFound, "group_not_found", "you do not belong to a group with that ref")
	case errors.Is(err, domain.ErrShareRequired):
		writeError(w, r, http.StatusForbidden, "insufficient_scope", "missing scope "+scopeShare)
	case errors.Is(err, memory.ErrConfirmationRequired):
		writeError(w, r, http.StatusBadRequest, "confirmation_required",
			"promotion requires the explicit confirm flag")
	case errors.Is(err, domain.ErrBadRegistryState):
		writeError(w, r, http.StatusConflict, "registry_state_conflict", err.Error())
	default:
		writeError(w, r, http.StatusInternalServerError, "internal", kind+" request failed")
	}
}

// registryScope is the caller of a registry write.
func registryScope(p auth.Principal, agentID string) domain.Scope {
	scope := scopeAs(p, agentID)
	scope.CanShare = p.HasScope(scopeShare)
	return scope
}

// registryChanged invalidates the caller's C2 cold render: blocks [2] and [3] are
// derived from rows that just changed. Other readers of a shared row need no bump,
// because the C2 key names the selected versions and a version never changes.
func (s *Server) registryChanged(r *http.Request, p auth.Principal) {
	if err := s.store.BumpCold(r.Context(), scopeOf(p), 1); err != nil {
		slog.Warn("cold cache not invalidated", "request_id", requestIDFrom(r.Context()), "error", err)
	}
}

// registryDetail describes a registry row in the audit log.
func registryDetail(name string, version int, status string, owner domain.Owner) map[string]any {
	detail := map[string]any{"name": name, "version": version, "status": status, "owner": owner.Kind}
	if owner.GroupRef != "" {
		detail["owner_group"] = owner.GroupRef
	}
	return detail
}

func (s *Server) audit(r *http.Request, p auth.Principal, action, targetType, targetID string, detail map[string]any) {
	if err := s.store.InsertAudit(r.Context(), scopeOf(p), action, targetType, targetID, detail); err != nil {
		slog.Error("audit", "action", action, "request_id", requestIDFrom(r.Context()), "err", err)
	}
}

func splitRegistryCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if v := strings.TrimSpace(part); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func registryLimit(raw string) int {
	limit := 0
	if raw == "" {
		return limit
	}
	for _, ch := range raw {
		if ch < '0' || ch > '9' {
			return 0
		}
		limit = limit*10 + int(ch-'0')
		if limit > 200 {
			return 200
		}
	}
	return limit
}
