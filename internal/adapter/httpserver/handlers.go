package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/platform/tracing"
	"github.com/huu-quyet/onemem/internal/usecase/memory"
)

type eventsRequest struct {
	Events []json.RawMessage `json:"events"`
}

type writeReceipt struct {
	Accepted   []acceptedEvent `json:"accepted"`
	Duplicates []acceptedEvent `json:"duplicates"`
	Rejected   []eventReject   `json:"rejected,omitempty"`
	ReceivedAt time.Time       `json:"received_at"`
	RequestID  string          `json:"request_id"`
}

type acceptedEvent struct {
	EventID string `json:"event_id"`
	Seq     int64  `json:"seq"`
}

type eventReject struct {
	Index   int    `json:"index"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	ctx, span := tracing.Start(r.Context(), "ingest")
	defer span.End()
	r = r.WithContext(ctx)
	p, _ := auth.FromContext(r.Context())

	var req eventsRequest
	if !s.decodeBody(w, r, &req) {
		return
	}
	if len(req.Events) == 0 {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "events must not be empty")
		return
	}
	if len(req.Events) > 100 {
		writeError(w, r, http.StatusRequestEntityTooLarge, "payload_too_large", "at most 100 events per batch")
		return
	}

	replay := r.Header.Get("X-OneMem-Replay") == "true"
	now := time.Now().UTC()
	evs := make([]event.Event, 0, len(req.Events))
	needsCurate := false
	for i, raw := range req.Events {
		ev, err := event.Parse(completeEnvelope(raw, p, now), event.Options{Replay: replay, Now: now})
		if err != nil {
			var ve *event.Error
			if errors.As(err, &ve) {
				writeJSON(w, http.StatusUnprocessableEntity, errorEnvelope{Error: apiError{
					Code: ve.APIErrorCode(), Message: ve.Message,
					Details:   map[string]any{"index": i, "field": ve.Field},
					RequestID: requestIDFrom(r.Context()),
				}})
				return
			}
			writeError(w, r, http.StatusUnprocessableEntity, "unprocessable_event", err.Error())
			return
		}
		if ev.TenantID != p.TenantID || ev.UserID != p.UserID {
			writeError(w, r, http.StatusForbidden, "tenant_mismatch", "tenant_id or user_id does not match the credential")
			return
		}
		switch ev.Kind {
		case event.KindNote:
			needsCurate = true
		case event.KindDecision:
			needsCurate = true
			// Confirmation is the hub's statement about who approved the
			// decision, never the client's. A caller cannot nominate someone
			// else by sending x-exp.confirmed_by: it is overwritten here.
			if ev.Extra == nil {
				ev.Extra = map[string]json.RawMessage{}
			}
			confirmedBy, err := json.Marshal(p.UserID)
			if err != nil {
				writeError(w, r, http.StatusInternalServerError, "internal", "could not record confirmation")
				return
			}
			ev.Extra["x-exp.confirmed_by"] = confirmedBy
		}
		if replay {
			// Record that the hub, not the adapter, accepted a historical transcript.
			if ev.Extra == nil {
				ev.Extra = map[string]json.RawMessage{}
			}
			ev.Extra["host.replay"] = json.RawMessage("true")
		}
		evs = append(evs, *ev)
	}
	// Notes and decisions are curated memory: they must come from a principal
	// allowed to write durable statements, not merely to record a transcript.
	if needsCurate && !p.HasScope("memory.curate") {
		writeError(w, r, http.StatusForbidden, "insufficient_scope", "missing scope memory.curate")
		return
	}

	out, fail := s.commitEvents(r, p, evs, replay, now)
	if fail != nil {
		writeError(w, r, fail.status, fail.code, fail.message)
		return
	}
	tracing.SetAttributes(span, tracing.Int(tracing.KeyEvents, len(out.Accepted)+len(out.Duplicates)+len(out.Rejected)))
	writeJSON(w, http.StatusOK, out)
}

// completeEnvelope fills what the credential and the clock already say, so a
// client need not know its own tenant and user ids: a service that delegates
// knows its users by their external refs only. What the client did send stays,
// and is checked like before.
func completeEnvelope(raw json.RawMessage, p auth.Principal, now time.Time) json.RawMessage {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return raw // event.Parse says what is wrong.
	}
	agentID := firstNonEmpty(p.AgentID, defaultMemoriesAgent)
	var own string
	if json.Unmarshal(fields["agent_id"], &own) == nil && own != "" {
		agentID = own
	}
	missing := false
	for name, value := range map[string]any{
		"tenant_id":  p.TenantID,
		"user_id":    p.UserID,
		"agent_id":   agentID,
		"ts":         now.Format(time.RFC3339Nano),
		"provenance": event.Provenance{Adapter: agentID + "/events"},
	} {
		// A client with typed structs sends "" for what it does not know.
		if have := string(fields[name]); have != "" && have != `""` && have != "null" {
			continue
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return raw
		}
		fields[name], missing = encoded, true
	}
	if !missing {
		return raw
	}
	out, err := json.Marshal(fields)
	if err != nil {
		return raw
	}
	return out
}

// serviceKey names the service that sent an event on behalf of the user.
const serviceKey = "x-exp.service_id"

// stampService records who really sent the event. It is the hub's statement, so
// a value the client sent is dropped.
func stampService(ev *event.Event, p auth.Principal) {
	delete(ev.Extra, serviceKey)
	if p.ServiceID == "" {
		return
	}
	if ev.Extra == nil {
		ev.Extra = map[string]json.RawMessage{}
	}
	ev.Extra[serviceKey] = json.RawMessage(strconv.Quote(p.ServiceID))
}

// commitFailure is a store error mapped to its HTTP status and API code.
type commitFailure struct {
	status        int
	code, message string
}

// commitEvents appends validated events and runs the write-path side effects
// every ingest route shares: metrics, prewarm after a session start, scheduled
// extraction and episode projection. Callers have already parsed each event
// through event.Parse and checked tenant, user and scopes.
func (s *Server) commitEvents(r *http.Request, p auth.Principal, evs []event.Event, replay bool, now time.Time) (writeReceipt, *commitFailure) {
	scope := scopeOf(p)
	for i := range evs {
		stampService(&evs[i], p)
	}
	receipt, err := s.store.AppendEvents(r.Context(), scope, evs, replay)
	if err != nil {
		switch {
		case errors.Is(err, domain.ErrSeqConflict):
			return writeReceipt{}, &commitFailure{http.StatusConflict, "seq_conflict", "seq already exists for the session"}
		case errors.Is(err, domain.ErrEventConflict):
			return writeReceipt{}, &commitFailure{http.StatusConflict, "event_id_conflict", "an event id is already stored with different content"}
		case errors.Is(err, domain.ErrMixedSessions):
			return writeReceipt{}, &commitFailure{http.StatusBadRequest, "invalid_request", "all events of a batch must belong to one session"}
		case errors.Is(err, domain.ErrUnknownSession):
			return writeReceipt{}, &commitFailure{http.StatusConflict, "session_mismatch", "session does not exist; send session_start first"}
		case errors.Is(err, domain.ErrSessionMismatch):
			return writeReceipt{}, &commitFailure{http.StatusConflict, "session_mismatch", "session id does not match the host session"}
		default:
			slog.Error("write events failed", "err", err)
			return writeReceipt{}, &commitFailure{http.StatusInternalServerError, "internal", "could not write events"}
		}
	}
	out := writeReceipt{ReceivedAt: now, RequestID: requestIDFrom(r.Context())}
	for _, a := range receipt.Accepted {
		out.Accepted = append(out.Accepted, acceptedEvent{EventID: a.EventID, Seq: a.Seq})
	}
	for _, d := range receipt.Duplicates {
		out.Duplicates = append(out.Duplicates, acceptedEvent{EventID: d.EventID, Seq: d.Seq})
	}
	for _, rj := range receipt.Rejected {
		out.Rejected = append(out.Rejected, eventReject{Index: rj.Index, Code: rj.Code, Message: rj.Message})
	}
	s.metrics.EventsIngested("accepted", len(out.Accepted))
	s.metrics.EventsIngested("duplicate", len(out.Duplicates))
	s.metrics.EventsIngested("rejected", len(out.Rejected))
	if out.Accepted == nil {
		out.Accepted = []acceptedEvent{}
	}
	if out.Duplicates == nil {
		out.Duplicates = []acceptedEvent{}
	}
	// A started or resumed session warms C2 and the hot entries for the queries it
	// is likely to repeat, so its first recall does not pay the full source pass.
	for _, a := range receipt.Accepted {
		for i := range evs {
			if evs[i].EventID != a.EventID || evs[i].Kind != event.KindSessionStart {
				continue
			}
			source := event.SessionSource("")
			if evs[i].Session != nil {
				source = evs[i].Session.Source
			}
			if source == event.SourceResume || source == event.SourceStartup {
				s.prewarmAfterStart(p, evs[i].AgentID, evs[i].SessionID)
			}
		}
	}
	// Extraction is scheduled, never run inline: the receipt does not wait for a
	// model, and a queue failure never fails the write. Replayed duplicates are
	// left out so a re-sent batch does not re-open a finished window.
	accepted := make(map[string]struct{}, len(receipt.Accepted))
	for _, a := range receipt.Accepted {
		accepted[a.EventID] = struct{}{}
	}
	s.enqueueExtraction(p, evs, accepted)
	s.projectEpisodes(scope, evs, accepted)
	return out, nil
}

// episodeProjector runs session-end episode rebuilds off the request path with
// bounded concurrency. It is process-wide because every Server of one process
// shares the same store and shutdown.
var episodeProjector = memory.NewEpisodeProjector(4)

// DrainEpisodeProjections waits for the episode rebuilds already scheduled by
// POST /v1/events. serve calls it on shutdown, after the listener stopped, so a
// session end accepted just before shutdown is still projected.
func DrainEpisodeProjections(ctx context.Context) error {
	return episodeProjector.Wait(ctx)
}

// projectEpisodes schedules a rebuild of the task windows of every session that
// just closed. The rebuild runs in the background: the receipt never waits for
// it, and the journal stays the source of truth, so a failed projection is
// logged and the next session end or a manual rebuild reproduces the same rows.
func (s *Server) projectEpisodes(scope domain.Scope, evs []event.Event, accepted map[string]struct{}) {
	for _, ev := range evs {
		if ev.Kind != event.KindSessionEnd {
			continue
		}
		if _, ok := accepted[ev.EventID]; !ok {
			continue
		}
		episodeProjector.Enqueue(s.store, scope, ev.SessionID)
	}
}
