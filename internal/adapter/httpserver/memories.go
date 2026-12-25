package httpserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/platform/tracing"
)

// POST /v1/memories is the plug-in surface for any agent, framework or harness
// that does not want to build Event v1 envelopes itself. The caller sends plain
// messages under its own agent id and session name; the hub derives the
// envelope (ids, session mapping, provenance), then runs the exact validation
// and write path of POST /v1/events. Facts are extracted in the background,
// as for any other turn.

const (
	// defaultMemoriesAgent is recorded when neither the body nor the
	// credential names an agent.
	defaultMemoriesAgent = "api-client"
	// defaultMemoriesSession groups messages sent without a session name.
	defaultMemoriesSession = "default"
	// maxMemoriesMessages keeps one call inside the events batch limit, with
	// room for the session_start the hub adds.
	maxMemoriesMessages = 99
)

type memoriesRequest struct {
	// AgentID is any id matching ^[a-z][a-z0-9-]{1,31}$; the agent is
	// registered on first use.
	AgentID string `json:"agent_id,omitempty"`
	// SessionID is the caller's own session or thread name, or a UUID. The hub
	// maps it to a stable session UUID per (tenant, user, agent, session).
	SessionID string `json:"session_id,omitempty"`
	// TurnID, RunID and ParentRunID are the caller's own ids; they group the
	// messages of this call in the timeline.
	TurnID      string `json:"turn_id,omitempty"`
	RunID       string `json:"run_id,omitempty"`
	ParentRunID string `json:"parent_run_id,omitempty"`
	// Content is a shortcut for a single user message.
	Content string `json:"content,omitempty"`
	// Messages are recorded in order as conversation turns.
	Messages []memoryMessage `json:"messages,omitempty"`
	// Entities are what this turn really worked with. They are counted once per
	// turn_id, or once per call without one, and feed the user's habits.
	Entities []domain.Entity `json:"entities,omitempty"`
	// Metadata is stored with every message as extra["x-metadata"].
	Metadata map[string]any `json:"metadata,omitempty"`
}

type memoryMessage struct {
	// ID makes a retry idempotent; without it each call records new turns.
	ID      string `json:"id,omitempty"`
	Role    string `json:"role"`
	Content string `json:"content"`
	// Timestamp is RFC 3339; it defaults to the time the hub received the call.
	Timestamp string `json:"timestamp,omitempty"`
}

type memoriesReceipt struct {
	SessionID  string          `json:"session_id"`
	AgentID    string          `json:"agent_id"`
	Accepted   []acceptedEvent `json:"accepted"`
	Duplicates []acceptedEvent `json:"duplicates"`
	Rejected   []eventReject   `json:"rejected,omitempty"`
	ReceivedAt time.Time       `json:"received_at"`
	RequestID  string          `json:"request_id"`
}

func (s *Server) handleMemories(w http.ResponseWriter, r *http.Request) {
	ctx, span := tracing.Start(r.Context(), "retain")
	defer span.End()
	r = r.WithContext(ctx)
	p, _ := auth.FromContext(r.Context())

	var req memoriesRequest
	if !s.decodeBody(w, r, &req) {
		return
	}
	msgs := req.Messages
	if req.Content != "" {
		if len(msgs) > 0 {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "send content or messages, not both")
			return
		}
		msgs = []memoryMessage{{Role: string(event.RoleUser), Content: req.Content}}
	}
	if len(msgs) == 0 {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "content or messages is required")
		return
	}
	if len(msgs) > maxMemoriesMessages {
		writeError(w, r, http.StatusRequestEntityTooLarge, "payload_too_large", "at most 99 messages per call")
		return
	}

	if len(req.Entities) > domain.MaxEntities {
		writeError(w, r, http.StatusBadRequest, "invalid_request", fmt.Sprintf("at most %d entities per call", domain.MaxEntities))
		return
	}
	for i := range req.Entities {
		if err := req.Entities[i].Normalize(); err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_request", fmt.Sprintf("entities[%d]: %v", i, err))
			return
		}
	}

	agentID := firstNonEmpty(req.AgentID, p.AgentID, defaultMemoriesAgent)
	hostSession := firstNonEmpty(strings.TrimSpace(req.SessionID), defaultMemoriesSession)
	sessionID := event.HostSessionID(p.TenantID, p.UserID, agentID, hostSession)
	replay := r.Header.Get("X-OneMem-Replay") == "true"
	now := time.Now().UTC()

	var metadata json.RawMessage
	if len(req.Metadata) > 0 {
		raw, err := json.Marshal(req.Metadata)
		if err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "metadata is not encodable")
			return
		}
		metadata = raw
	}

	prov := event.Provenance{Adapter: agentID + "/memories"}
	if !isUUID(hostSession) {
		prov.HostSessionID = hostSession
	}
	drafts := make([]event.Event, 0, len(msgs)+1)
	start := event.HostSessionStart(p.TenantID, p.UserID, agentID, sessionID)
	start.Ts, start.Provenance = now.Format(time.RFC3339Nano), prov
	drafts = append(drafts, start)
	for _, m := range msgs {
		content := m.Content
		id := event.NewUUIDv7()
		if m.ID != "" {
			id = event.DeterministicID("memories-message", p.TenantID, agentID, sessionID, m.ID)
		}
		ts := now.Format(time.RFC3339Nano)
		if m.Timestamp != "" {
			ts = m.Timestamp
		}
		ev := event.Event{
			SchemaVersion: 1, EventID: id,
			TenantID: p.TenantID, UserID: p.UserID, AgentID: agentID, SessionID: sessionID,
			TurnID: req.TurnID, RunID: req.RunID, ParentRunID: req.ParentRunID,
			Ts: ts, Kind: event.KindTurn, Role: event.Role(m.Role), Content: &content,
			Provenance: prov,
		}
		if m.ID != "" {
			ev.Provenance.HostEventID = m.ID
		}
		if metadata != nil {
			ev.Extra = map[string]json.RawMessage{"x-metadata": metadata}
		}
		drafts = append(drafts, ev)
	}
	if len(req.Entities) > 0 {
		raw, err := json.Marshal(req.Entities)
		if err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "entities are not encodable")
			return
		}
		last := &drafts[len(drafts)-1]
		if last.Extra == nil {
			last.Extra = map[string]json.RawMessage{}
		}
		last.Extra[domain.EntitiesKey] = raw
	}

	// Every derived envelope goes through event.Parse, the same schema, size
	// and secret checks POST /v1/events applies.
	evs := make([]event.Event, 0, len(drafts))
	for i, d := range drafts {
		raw, err := json.Marshal(d)
		if err != nil {
			writeError(w, r, http.StatusInternalServerError, "internal", "could not encode event")
			return
		}
		ev, err := event.Parse(raw, event.Options{Replay: replay, Now: now})
		if err != nil {
			var ve *event.Error
			if errors.As(err, &ve) {
				writeJSON(w, http.StatusUnprocessableEntity, errorEnvelope{Error: apiError{
					Code: ve.APIErrorCode(), Message: ve.Message,
					// Index counts messages; the session start the hub adds is -1.
					Details:   map[string]any{"index": i - 1, "field": ve.Field},
					RequestID: requestIDFrom(r.Context()),
				}})
				return
			}
			writeError(w, r, http.StatusUnprocessableEntity, "unprocessable_event", err.Error())
			return
		}
		if replay {
			if ev.Extra == nil {
				ev.Extra = map[string]json.RawMessage{}
			}
			ev.Extra["host.replay"] = json.RawMessage("true")
		}
		evs = append(evs, *ev)
	}

	out, fail := s.commitEvents(r, p, evs, replay, now)
	if fail != nil {
		writeError(w, r, fail.status, fail.code, fail.message)
		return
	}
	tracing.SetAttributes(span, tracing.Int(tracing.KeyEvents, len(out.Accepted)+len(out.Duplicates)+len(out.Rejected)))
	writeJSON(w, http.StatusOK, memoriesReceipt{
		SessionID: sessionID, AgentID: agentID,
		Accepted: out.Accepted, Duplicates: out.Duplicates, Rejected: out.Rejected,
		ReceivedAt: out.ReceivedAt, RequestID: out.RequestID,
	})
}

func isUUID(s string) bool {
	_, err := uuid.Parse(s)
	return err == nil && len(s) == 36
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
