package recall_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/usecase/recall"
)

type traceStore struct {
	saved map[string][]domain.RecallTrace
	err   error
}

func (s *traceStore) SaveRecallTraces(ctx context.Context, tenant string, traces []domain.RecallTrace, _ time.Duration) error {
	if s.err != nil {
		return s.err
	}
	if s.saved == nil {
		s.saved = map[string][]domain.RecallTrace{}
	}
	s.saved[tenant] = append(s.saved[tenant], traces...)
	return ctx.Err()
}

func TestRecallIsTracedOnAMissAndOnAHit(t *testing.T) {
	const eventID = "0190a1b2-0000-7000-8000-000000000001"
	st := &fakeStore{facts: []domain.FactHit{{ID: "f1", Kind: "preference", Statement: "Prefers tea", Confidence: 1, ValidFrom: time.Now(), SourceEventIDs: []string{eventID}}}}
	svc, sink := cached(st), &traceStore{}
	svc.Traces = recall.NewTraceLog(sink, time.Hour, nil)
	scope := alice
	scope.SessionID = strings.Repeat("x", 300) // too long to store
	var ids []string
	for _, turn := range []string{"t-1", "t-2"} { // the ids do not keep the second from the cache
		res, err := svc.Recall(context.Background(), scope, recall.Request{Query: "tea", TurnID: turn, RunID: "run-of-" + turn}, resolved())
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, res.TraceID)
	}
	gone, cancel := context.WithCancel(context.Background())
	cancel() // the caller that flushes may hang up
	svc.Traces.Flush(gone)
	got := sink.saved[scope.TenantID]
	if len(got) != 2 || got[0].ID != ids[0] || got[1].ID != ids[1] || ids[0] == ids[1] {
		t.Fatalf("saved %+v for %v", got, ids)
	}
	if got[0].Cache != "" || got[1].Cache != "c3" {
		t.Errorf("cache = %q then %q, want a miss then c3", got[0].Cache, got[1].Cache)
	}
	for i, turn := range []string{"t-1", "t-2"} {
		if got[i].TurnID != turn || got[i].RunID != "run-of-"+turn {
			t.Errorf("trace %d is of turn %q, run %q, want those of its own request (%s)", i, got[i].TurnID, got[i].RunID, turn)
		}
	}
	for _, tr := range got {
		if len(tr.Items) != 1 || tr.Items[0].ID != "f1" || tr.Items[0].Rank != 1 || len(tr.Items[0].Sources) == 0 {
			t.Errorf("items = %+v, want f1 with its sources", tr.Items)
		}
		if !slices.Equal(tr.SourceEventIDs, []string{eventID}) || tr.SessionID != "" || tr.PolicyVersion != "pv" || tr.UserID != alice.UserID {
			t.Errorf("trace = %+v", tr)
		}
	}
}

// The rendered context has caches of its own, which the ids must not split either.
func TestTurnAndRunDoNotSplitTheContextCaches(t *testing.T) {
	st := &fakeStore{facts: []domain.FactHit{{ID: "f1", Kind: "preference", Statement: "Prefers tea", Confidence: 1, ValidFrom: time.Now()}}}
	svc := cached(st)
	ask := func(turn string) recall.Result {
		res, err := svc.Recall(context.Background(), alice, recall.Request{Query: "tea", WithContext: true, TurnID: turn, RunID: turn}, resolved())
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	first, reads := ask("t-1"), st.factReads
	second := ask("t-2")
	if second.Retrieval != recall.CacheHit || st.factReads != reads || second.Context.Rendered != first.Context.Rendered {
		t.Errorf("another turn: %s, fact reads %d -> %d", second.Retrieval, reads, st.factReads)
	}
}

func TestRecallRefusesIdsAnEventCannotCarry(t *testing.T) {
	svc := cached(&fakeStore{})
	for _, req := range []recall.Request{{Query: "tea", TurnID: "has space"}, {Query: "tea", RunID: strings.Repeat("x", 129)}} {
		var invalid *recall.InvalidRequestError
		if _, err := svc.Recall(context.Background(), alice, req, resolved()); !errors.As(err, &invalid) {
			t.Errorf("turn %q, run %q: %v, want an invalid request", req.TurnID, req.RunID, err)
		}
	}
}

// A store that fails, or cannot keep up, costs traces and nothing else.
func TestTracesNeverFailARecall(t *testing.T) {
	svc, dropped := cached(&fakeStore{}), 0
	svc.Traces = recall.NewTraceLog(&traceStore{err: errors.New("down")}, time.Hour, func(n int) { dropped += n })
	ask := func() string {
		res, err := svc.Recall(context.Background(), alice, recall.Request{Query: "tea"}, resolved())
		if err != nil {
			t.Fatal(err)
		}
		return res.TraceID
	}
	const queue = 4096
	for range queue {
		if ask() == "" {
			t.Fatal("dropped before the queue was full")
		}
	}
	if id := ask(); id != "" || dropped != 1 {
		t.Fatalf("full queue: trace %q, %d dropped", id, dropped)
	}
	svc.Traces.Flush(context.Background())
	if dropped != queue+1 {
		t.Errorf("%d dropped, want every trace the store refused", dropped)
	}
}
