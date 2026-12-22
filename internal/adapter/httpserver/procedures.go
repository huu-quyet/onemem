package httpserver

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/usecase/memory"
)

type procedureView struct {
	ID               string    `json:"id"`
	Owner            string    `json:"owner"`
	OwnerAgentID     string    `json:"owner_agent_id,omitempty"`
	Name             string    `json:"name"`
	Version          int       `json:"version"`
	Goal             string    `json:"goal"`
	Steps            []string  `json:"steps"`
	Preconditions    []string  `json:"preconditions"`
	SuccessCriteria  []string  `json:"success_criteria"`
	Guards           []string  `json:"guards"`
	Branches         []string  `json:"branches"`
	Domains          []string  `json:"domains"`
	Agents           []string  `json:"agents"`
	Status           string    `json:"status"`
	ShadowRuns       int       `json:"shadow_runs"`
	ShadowSuccesses  int       `json:"shadow_successes"`
	ShadowSuccessPct float64   `json:"shadow_success_rate"`
	SourceEventIDs   []string  `json:"source_event_ids"`
	EmbeddingModel   string    `json:"embedding_model,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

type procedureRequest struct {
	AgentID         string   `json:"agent_id"`
	Owner           string   `json:"owner"`
	Name            string   `json:"name"`
	Goal            string   `json:"goal"`
	Steps           []string `json:"steps"`
	Preconditions   []string `json:"preconditions"`
	SuccessCriteria []string `json:"success_criteria"`
	Guards          []string `json:"guards"`
	Branches        []string `json:"branches"`
	Domains         []string `json:"domains"`
	Agents          []string `json:"agents"`
	Status          string   `json:"status"`
	SourceEventIDs  []string `json:"source_event_ids"`
	TenantID        string   `json:"tenant_id"`
	UserID          string   `json:"user_id"`
}

type procedureRunRequest struct {
	AgentID     string   `json:"agent_id"`
	ProcedureID string   `json:"procedure_id"`
	SessionID   string   `json:"session_id"`
	EventIDs    []string `json:"event_ids"`
	TenantID    string   `json:"tenant_id"`
	UserID      string   `json:"user_id"`
}

type procedureRunFinishRequest struct {
	AgentID  string          `json:"agent_id"`
	Status   string          `json:"status"`
	Outcome  json.RawMessage `json:"outcome"`
	EventIDs []string        `json:"event_ids"`
	TenantID string          `json:"tenant_id"`
	UserID   string          `json:"user_id"`
}

type procedureRunView struct {
	ID          string          `json:"id"`
	ProcedureID string          `json:"procedure_id"`
	SessionID   string          `json:"session_id,omitempty"`
	Status      string          `json:"status"`
	Outcome     json.RawMessage `json:"outcome,omitempty"`
	EventIDs    []string        `json:"event_ids"`
	StartedAt   time.Time       `json:"started_at"`
	FinishedAt  *time.Time      `json:"finished_at,omitempty"`
}

type episodeView struct {
	ID        string    `json:"id"`
	AgentID   string    `json:"agent_id,omitempty"`
	SessionID string    `json:"session_id,omitempty"`
	Goal      string    `json:"goal"`
	Actions   []string  `json:"actions"`
	Outcome   string    `json:"outcome"`
	EventIDs  []string  `json:"event_ids"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`
}

func (s *Server) handleCreateProcedure(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok {
		writeError(w, r, http.StatusUnauthorized, "unauthenticated", "missing principal")
		return
	}
	var body procedureRequest
	if !decodeRegistryBody(w, r, s, &body) {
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
	if err := validateProcedureRequest(body); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	owner, err := domain.NewOwner(body.Owner, agentID)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	proc, err := s.store.PutProcedure(r.Context(), registryScope(p, agentID), domain.ProcedureInput{
		Owner:           owner,
		Name:            strings.TrimSpace(body.Name),
		Goal:            body.Goal,
		Steps:           body.Steps,
		Preconditions:   body.Preconditions,
		SuccessCriteria: body.SuccessCriteria,
		Guards:          body.Guards,
		Branches:        body.Branches,
		Domains:         body.Domains,
		Agents:          body.Agents,
		Status:          body.Status,
		SourceEventIDs:  body.SourceEventIDs,
	})
	if err != nil {
		writeRegistryError(w, r, err, "procedure")
		return
	}
	s.registryChanged(r, p)
	s.auditRegistry(r, p, "procedure.create", "procedure", proc.ID, map[string]any{
		"name": proc.Name, "version": proc.Version, "status": proc.Status, "owner": proc.Owner.Kind,
	})
	writeJSON(w, http.StatusCreated, map[string]any{
		"procedure":  procedureFromStore(proc),
		"request_id": requestIDFrom(r.Context()),
	})
}

func (s *Server) handleListProcedures(w http.ResponseWriter, r *http.Request) {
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
	procs, err := s.store.ListProcedures(r.Context(), domain.Scope{
		TenantID: p.TenantID, UserID: p.UserID, AgentID: agentID,
	}, domain.RegistryQuery{
		Name:     strings.TrimSpace(r.URL.Query().Get("name")),
		Statuses: splitRegistryCSV(r.URL.Query().Get("status")),
		AgentID:  agentID,
		Domains:  splitRegistryCSV(r.URL.Query().Get("domains")),
		Limit:    registryLimit(r.URL.Query().Get("limit")),
	})
	if err != nil {
		writeRegistryError(w, r, err, "procedure")
		return
	}
	views := make([]procedureView, 0, len(procs))
	for _, proc := range procs {
		views = append(views, procedureFromStore(proc))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"procedures": views,
		"request_id": requestIDFrom(r.Context()),
	})
}

func (s *Server) handleGetProcedure(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok {
		writeError(w, r, http.StatusUnauthorized, "unauthenticated", "missing principal")
		return
	}
	id := r.PathValue("id")
	if !domain.IsUUID(id) {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "procedure id must be a UUID")
		return
	}
	agentID, err := profileAgent(r.URL.Query().Get("agent_id"), p)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	proc, err := s.store.ProcedureByID(r.Context(), domain.Scope{
		TenantID: p.TenantID, UserID: p.UserID, AgentID: agentID,
	}, id)
	if err != nil {
		writeRegistryError(w, r, err, "procedure")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"procedure":  procedureFromStore(proc),
		"request_id": requestIDFrom(r.Context()),
	})
}

func (s *Server) handlePromoteProcedure(w http.ResponseWriter, r *http.Request) {
	s.promoteOrRetireProcedure(w, r, true)
}

func (s *Server) handleDeprecateProcedure(w http.ResponseWriter, r *http.Request) {
	s.promoteOrRetireProcedure(w, r, false)
}

// promoteOrRetireProcedure gates activation on the configured evidence floor
// plus the explicit confirmation flag. Nothing activates a procedure on its own.
func (s *Server) promoteOrRetireProcedure(w http.ResponseWriter, r *http.Request, promote bool) {
	p, ok := auth.FromContext(r.Context())
	if !ok {
		writeError(w, r, http.StatusUnauthorized, "unauthenticated", "missing principal")
		return
	}
	id := r.PathValue("id")
	if !domain.IsUUID(id) {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "procedure id must be a UUID")
		return
	}
	var body registryPromoteRequest
	if !decodeRegistryBody(w, r, s, &body) {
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

	var proc domain.Procedure
	if promote {
		pol := s.policies.ForScope(r.Context(), p.TenantID, "").Policy
		minRuns, minRate := pol.PromoteGate()
		proc, err = registry.PromoteProcedure(r.Context(), scope, id, memory.PromoteGate{
			MinRuns: minRuns, MinRate: minRate,
		}, body.Confirm)
	} else {
		proc, err = registry.DeprecateProcedure(r.Context(), scope, id)
	}
	if err != nil {
		writeRegistryError(w, r, err, "procedure")
		return
	}
	s.registryChanged(r, p)
	action := "procedure.deprecate"
	if promote {
		action = "procedure.promote"
	}
	s.auditRegistry(r, p, action, "procedure", proc.ID, map[string]any{
		"name": proc.Name, "version": proc.Version, "status": proc.Status, "owner": proc.Owner.Kind,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"procedure":  procedureFromStore(proc),
		"request_id": requestIDFrom(r.Context()),
	})
}

// handleStartProcedureRun opens a run. The counters stay untouched until the run
// finishes, so an abandoned run is not evidence either way.
func (s *Server) handleStartProcedureRun(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok {
		writeError(w, r, http.StatusUnauthorized, "unauthenticated", "missing principal")
		return
	}
	var body procedureRunRequest
	if !decodeRegistryBody(w, r, s, &body) {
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
	if !domain.IsUUID(body.ProcedureID) {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "procedure_id must be a UUID")
		return
	}
	if body.SessionID != "" && !domain.IsUUID(body.SessionID) {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "session_id must be a UUID")
		return
	}
	if err := validateEventIDs(body.EventIDs); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	run, err := s.store.StartProcedureRun(r.Context(), domain.Scope{
		TenantID: p.TenantID, UserID: p.UserID, AgentID: agentID,
	}, domain.ProcedureRunInput{
		ProcedureID: body.ProcedureID,
		SessionID:   body.SessionID,
		EventIDs:    body.EventIDs,
	})
	if err != nil {
		writeRegistryError(w, r, err, "procedure_run")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"run":        runFromStore(run),
		"request_id": requestIDFrom(r.Context()),
	})
}

// handleFinishProcedureRun closes a run and returns the procedure so the caller
// sees the counters move.
func (s *Server) handleFinishProcedureRun(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok {
		writeError(w, r, http.StatusUnauthorized, "unauthenticated", "missing principal")
		return
	}
	runID := r.PathValue("id")
	if !domain.IsUUID(runID) {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "run id must be a UUID")
		return
	}
	var body procedureRunFinishRequest
	if !decodeRegistryBody(w, r, s, &body) {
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
	switch body.Status {
	case "succeeded", "failed", "abandoned":
	default:
		writeError(w, r, http.StatusBadRequest, "invalid_request",
			"status must be succeeded, failed or abandoned")
		return
	}
	if len(body.Outcome) > 0 && !json.Valid(body.Outcome) {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "outcome must be valid JSON")
		return
	}
	if err := validateEventIDs(body.EventIDs); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	scope := domain.Scope{TenantID: p.TenantID, UserID: p.UserID, AgentID: agentID}
	run, err := s.store.FinishProcedureRun(r.Context(), scope, runID, domain.ProcedureRunFinish{
		Status:   body.Status,
		Outcome:  body.Outcome,
		EventIDs: body.EventIDs,
	})
	if err != nil {
		writeRegistryError(w, r, err, "procedure_run")
		return
	}
	s.registryChanged(r, p)
	proc, err := s.store.ProcedureByID(r.Context(), scope, run.ProcedureID)
	if err != nil {
		writeRegistryError(w, r, err, "procedure")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"run":        runFromStore(run),
		"procedure":  procedureFromStore(proc),
		"request_id": requestIDFrom(r.Context()),
	})
}

func (s *Server) handleListProcedureRuns(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok {
		writeError(w, r, http.StatusUnauthorized, "unauthenticated", "missing principal")
		return
	}
	procedureID := r.URL.Query().Get("procedure_id")
	if !domain.IsUUID(procedureID) {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "procedure_id must be a UUID")
		return
	}
	agentID, err := profileAgent(r.URL.Query().Get("agent_id"), p)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	runs, err := s.store.ProcedureRuns(r.Context(), domain.Scope{
		TenantID: p.TenantID, UserID: p.UserID, AgentID: agentID,
	}, procedureID, registryLimit(r.URL.Query().Get("limit")))
	if err != nil {
		writeRegistryError(w, r, err, "procedure_run")
		return
	}
	views := make([]procedureRunView, 0, len(runs))
	for _, run := range runs {
		views = append(views, runFromStore(run))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"runs":       views,
		"request_id": requestIDFrom(r.Context()),
	})
}

func (s *Server) handleListEpisodes(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok {
		writeError(w, r, http.StatusUnauthorized, "unauthenticated", "missing principal")
		return
	}
	sessionID := r.URL.Query().Get("session_id")
	if sessionID != "" && !domain.IsUUID(sessionID) {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "session_id must be a UUID")
		return
	}
	agentID, err := profileAgent(r.URL.Query().Get("agent_id"), p)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	eps, err := s.store.ListEpisodes(r.Context(), domain.Scope{
		TenantID: p.TenantID, UserID: p.UserID, AgentID: agentID,
	}, domain.EpisodeQuery{SessionID: sessionID, Limit: registryLimit(r.URL.Query().Get("limit"))})
	if err != nil {
		writeRegistryError(w, r, err, "episode")
		return
	}
	views := make([]episodeView, 0, len(eps))
	for _, ep := range eps {
		views = append(views, episodeView{
			ID:        ep.ID,
			AgentID:   ep.AgentID,
			SessionID: ep.SessionID,
			Goal:      ep.Goal,
			Actions:   nonNil(ep.Actions),
			Outcome:   ep.Outcome,
			EventIDs:  nonNil(ep.EventIDs),
			StartedAt: ep.StartedAt,
			EndedAt:   ep.EndedAt,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"episodes":   views,
		"request_id": requestIDFrom(r.Context()),
	})
}

func validateProcedureRequest(body procedureRequest) error {
	if err := validateRegistryName(body.Name); err != nil {
		return err
	}
	if strings.TrimSpace(body.Goal) == "" {
		return errors.New("goal is required")
	}
	if len([]rune(body.Goal)) > maxRegistryTextRunes {
		return errors.New("goal is too long")
	}
	if len(body.Steps) == 0 {
		return errors.New("steps are required")
	}
	if len(body.Steps) > maxRegistrySteps {
		return errors.New("too many steps")
	}
	for _, step := range body.Steps {
		if strings.TrimSpace(step) == "" {
			return errors.New("steps must not be empty")
		}
	}
	if len(body.Guards) > maxRegistryGuards {
		return errors.New("too many guards")
	}
	if len(body.Branches) > maxRegistryBranches {
		return errors.New("too many branches")
	}
	if len(body.Domains) > maxRegistryDomains {
		return errors.New("too many domains")
	}
	if len(body.Agents) > maxRegistryAgents {
		return errors.New("too many agents")
	}
	return validateRegistryStatus(body.Status)
}

func validateEventIDs(ids []string) error {
	for _, id := range ids {
		if !domain.IsUUID(id) {
			return errors.New("event_ids must all be UUIDs")
		}
	}
	return nil
}

func procedureFromStore(p domain.Procedure) procedureView {
	return procedureView{
		ID:               p.ID,
		Owner:            p.Owner.Kind,
		OwnerAgentID:     p.Owner.AgentID,
		Name:             p.Name,
		Version:          p.Version,
		Goal:             p.Goal,
		Steps:            nonNil(p.Steps),
		Preconditions:    nonNil(p.Preconditions),
		SuccessCriteria:  nonNil(p.SuccessCriteria),
		Guards:           nonNil(p.Guards),
		Branches:         nonNil(p.Branches),
		Domains:          nonNil(p.Domains),
		Agents:           nonNil(p.Agents),
		Status:           p.Status,
		ShadowRuns:       p.ShadowRuns,
		ShadowSuccesses:  p.ShadowSuccesses,
		ShadowSuccessPct: p.ShadowSuccessRate,
		SourceEventIDs:   nonNil(p.SourceEventIDs),
		EmbeddingModel:   p.EmbeddingModel,
		CreatedAt:        p.CreatedAt,
		UpdatedAt:        p.UpdatedAt,
	}
}

func runFromStore(run domain.ProcedureRun) procedureRunView {
	view := procedureRunView{
		ID:          run.ID,
		ProcedureID: run.ProcedureID,
		SessionID:   run.SessionID,
		Status:      run.Status,
		EventIDs:    nonNil(run.EventIDs),
		StartedAt:   run.StartedAt,
		FinishedAt:  run.FinishedAt,
	}
	if len(run.Outcome) > 0 {
		view.Outcome = json.RawMessage(run.Outcome)
	}
	return view
}
