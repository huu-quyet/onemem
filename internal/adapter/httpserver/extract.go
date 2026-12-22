package httpserver

import (
	"context"
	"log/slog"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
)

// ExtractionQueue accepts a window that should be turned into candidates. The
// server only hands over coordinates; a worker drains the queue, so a turn's
// latency never depends on a model.
type ExtractionQueue interface {
	Enqueue(ctx context.Context, scope domain.Scope, in domain.JobInput) error
}

// WithExtractionQueue enables background extraction of accepted turns. Without a
// queue the hub stores events only and extraction stays a manual step.
func (s *Server) WithExtractionQueue(q ExtractionQueue) *Server {
	s.extract = q
	return s
}

// enqueueExtraction schedules one window for the events just accepted. It runs in
// its own goroutine so a slow enqueue can never delay the receipt, and it drops
// work rather than failing the request if the queue write fails.
func (s *Server) enqueueExtraction(p auth.Principal, events []event.Event, accepted map[string]struct{}) {
	if s.extract == nil {
		return
	}
	trigger := ""
	sessionID := ""
	var start, end time.Time
	for _, ev := range events {
		if _, ok := accepted[ev.EventID]; !ok {
			continue
		}
		if !extractable(ev.Kind) {
			if ev.Kind == event.KindSessionEnd {
				trigger = string(event.KindSessionEnd)
				sessionID = ev.SessionID
			}
			continue
		}
		ts, err := time.Parse(time.RFC3339Nano, ev.Ts)
		if err != nil {
			continue
		}
		if sessionID == "" {
			sessionID = ev.SessionID
			start = ts
		}
		end = ts
	}
	if sessionID == "" {
		return
	}
	if trigger == "" {
		trigger = string(event.KindTurn)
	}
	in := domain.JobInput{Kind: "extract", Trigger: trigger, SessionID: sessionID, WindowStart: start, WindowEnd: end}
	scope := domain.Scope{TenantID: p.TenantID, UserID: p.UserID, AgentID: p.AgentID}
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(context.Background()), 5*time.Second)
		defer cancel()
		if err := s.extract.Enqueue(ctx, scope, in); err != nil {
			slog.Warn("enqueue extraction failed", "session", sessionID, "err", err)
		}
	}()
}

// extractable reports whether an event can carry a memory worth extracting.
func extractable(kind event.Kind) bool {
	switch kind {
	case event.KindTurn, event.KindNote, event.KindDecision, event.KindCompaction:
		return true
	default:
		return false
	}
}
