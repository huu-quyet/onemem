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

// enqueueExtraction schedules one window per session of the events just accepted.
// It runs in its own goroutine so a slow enqueue can never delay the receipt, and
// it drops work rather than failing the request if the queue write fails.
func (s *Server) enqueueExtraction(p auth.Principal, events []event.Event, accepted map[string]struct{}) {
	if s.extract == nil {
		return
	}
	jobs := extractionJobs(events, accepted)
	if len(jobs) == 0 {
		return
	}
	scope := scopeOf(p)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, in := range jobs {
			if err := s.extract.Enqueue(ctx, scope, in); err != nil {
				slog.Warn("enqueue extraction failed", "session", in.SessionID, "err", err)
			}
		}
	}()
}

// extractionJobs names, per session, the time span of the accepted events. A
// session that only ended in this batch has no span: all of it is read.
func extractionJobs(events []event.Event, accepted map[string]struct{}) []domain.JobInput {
	var jobs []domain.JobInput
	index := map[string]int{}
	for i := range events {
		ev := &events[i]
		ends := ev.Kind == event.KindSessionEnd
		if _, ok := accepted[ev.EventID]; !ok || !ends && !extractable(ev.Kind) {
			continue
		}
		ts, err := time.Parse(time.RFC3339Nano, ev.Ts)
		if err != nil {
			continue
		}
		at, ok := index[ev.SessionID]
		if !ok {
			at = len(jobs)
			index[ev.SessionID] = at
			jobs = append(jobs, domain.JobInput{Kind: "extract", Trigger: string(event.KindTurn), SessionID: ev.SessionID})
		}
		job := &jobs[at]
		if ends {
			job.Trigger = string(event.KindSessionEnd)
			continue
		}
		// A batch may arrive out of order, and an inverted window reads nothing.
		if job.WindowStart.IsZero() || ts.Before(job.WindowStart) {
			job.WindowStart = ts
		}
		if ts.After(job.WindowEnd) {
			job.WindowEnd = ts
		}
	}
	return jobs
}

// extractable reports whether an event can carry a memory worth extracting.
func extractable(kind event.Kind) bool {
	switch kind {
	case event.KindTurn, event.KindNote, event.KindCompaction:
		return true
	default:
		return false
	}
}
