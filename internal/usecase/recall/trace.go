package recall

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/domain"
)

// TraceStore keeps recall traces.
type TraceStore interface {
	SaveRecallTraces(ctx context.Context, tenantID string, traces []domain.RecallTrace, keep time.Duration) error
}

const (
	// traceQueue bounds the traces waiting for a write; more are dropped.
	traceQueue = 4096
	// traceInterval is how long a trace waits, so that one write carries many.
	traceInterval = 250 * time.Millisecond
	traceTimeout  = 5 * time.Second
	// traceLabel bounds the caller's session and agent names.
	traceLabel = 256
)

// TraceLog writes recall traces behind the requests. A slow or failing store
// costs traces, never a recall.
type TraceLog struct {
	store TraceStore
	keep  time.Duration
	// onDrop observes traces that were lost; nil observes nothing.
	onDrop func(n int)

	mu      sync.Mutex
	pending []tenantTrace
	// writing is held for a whole write, so Flush also waits for one in progress.
	writing sync.Mutex
}

type tenantTrace struct {
	tenant string
	trace  domain.RecallTrace
}

// NewTraceLog keeps traces for the given time. Run must run for them to be
// written without a Flush.
func NewTraceLog(store TraceStore, keep time.Duration, onDrop func(n int)) *TraceLog {
	return &TraceLog{store: store, keep: keep, onDrop: onDrop}
}

// Run writes the queued traces until ctx ends. The caller flushes what is left.
func (l *TraceLog) Run(ctx context.Context) error {
	tick := time.NewTicker(traceInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
			l.Flush(ctx)
		}
	}
}

// Flush writes everything recorded before the call, for every tenant. It does not
// stop with ctx, because the traces are not only the caller's. A trace it cannot
// write is dropped: traces are not worth a retry queue.
func (l *TraceLog) Flush(ctx context.Context) {
	if l == nil {
		return
	}
	l.writing.Lock()
	defer l.writing.Unlock()
	l.mu.Lock()
	pending := l.pending
	l.pending = nil
	l.mu.Unlock()
	if len(pending) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), traceTimeout)
	defer cancel()
	byTenant := map[string][]domain.RecallTrace{}
	for _, p := range pending {
		byTenant[p.tenant] = append(byTenant[p.tenant], p.trace)
	}
	for tenant, traces := range byTenant {
		if err := l.store.SaveRecallTraces(ctx, tenant, traces, l.keep); err != nil {
			slog.Warn("recall traces dropped", "count", len(traces), "err", err)
			l.dropped(len(traces))
		}
	}
}

// record queues a trace and reports whether it was accepted.
func (l *TraceLog) record(tenant string, t domain.RecallTrace) bool {
	l.mu.Lock()
	full := len(l.pending) >= traceQueue
	if !full {
		l.pending = append(l.pending, tenantTrace{tenant: tenant, trace: t})
	}
	l.mu.Unlock()
	if full {
		l.dropped(1)
	}
	return !full
}

func (l *TraceLog) dropped(n int) {
	if l.onDrop != nil {
		l.onDrop(n)
	}
}

// trace records what a request was answered with and returns the trace id, or ""
// when traces are off or the queue is full.
func (s *Service) trace(snap snapshot, req Request, from layer, out Result, took time.Duration) string {
	if s.Traces == nil {
		return ""
	}
	id, err := uuid.NewV7()
	if err != nil {
		return ""
	}
	t := domain.RecallTrace{
		ID: id.String(), UserID: snap.scope.UserID,
		AgentID: label(snap.scope.AgentID), SessionID: label(snap.scope.SessionID), ScopeKey: snap.scope.ScopeKey,
		TurnID: req.TurnID, RunID: req.RunID,
		Kinds: req.Kinds, Items: make([]domain.TracedItem, 0, len(out.Items)), Cache: string(from),
		PolicyVersion: snap.policy.Version, IndexVersion: snap.indexVersion, Degraded: out.Degraded,
		Latency: took, CreatedAt: time.Now().UTC(),
	}
	for i, it := range out.Items {
		t.Items = append(t.Items, domain.TracedItem{ID: it.ID, Kind: it.Kind, Rank: i + 1, Score: it.Score, Sources: it.Sources})
		t.SourceEventIDs = append(t.SourceEventIDs, it.EventIDs...)
	}
	slices.Sort(t.SourceEventIDs)
	t.SourceEventIDs = slices.Compact(t.SourceEventIDs)
	if !s.Traces.record(snap.scope.TenantID, t) {
		return ""
	}
	return t.ID
}

// label keeps a caller's name only if the store can hold it: one bad name would
// fail the write of every trace in its batch.
func label(v string) string {
	if len(v) > traceLabel || strings.ContainsRune(v, 0) {
		return ""
	}
	return v
}
