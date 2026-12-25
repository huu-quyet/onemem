package embedding

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/llm"
)

type fakeStore struct {
	facts   map[string]string // fact id -> statement
	owner   map[string]domain.Scope
	pending []domain.WorkItem
	vectors map[string][]float32
	hot     map[domain.Scope]int
	later   []string
}

func (f *fakeStore) DeferEmbedding(_ context.Context, _ domain.Scope, _, id string) error {
	f.later = append(f.later, id)
	return nil
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		facts:   map[string]string{},
		owner:   map[string]domain.Scope{},
		vectors: map[string][]float32{},
		hot:     map[domain.Scope]int{},
	}
}

func (f *fakeStore) add(scope domain.Scope, id, text string) {
	f.facts[id] = text
	f.owner[id] = scope
	f.pending = append(f.pending, domain.WorkItem{TenantID: scope.TenantID, UserID: scope.UserID, FactID: id})
}

func (f *fakeStore) IndexMeta(context.Context) (domain.IndexMeta, error) {
	return domain.IndexMeta{Model: "test", Dim: 2, Version: 1}, nil
}

func (f *fakeStore) PendingEmbeddings(_ context.Context, limit int) ([]domain.WorkItem, error) {
	if limit > len(f.pending) {
		limit = len(f.pending)
	}
	out := f.pending[:limit]
	f.pending = f.pending[limit:]
	return out, nil
}

func (f *fakeStore) FactStatement(_ context.Context, s domain.Scope, id string) (string, error) {
	if got, ok := f.owner[id]; !ok || got != s {
		return "", domain.ErrNotFound
	}
	return f.facts[id], nil
}

func (f *fakeStore) SetFactEmbedding(_ context.Context, s domain.Scope, id, model string, vec []float32) error {
	if got, ok := f.owner[id]; !ok || got != s {
		return domain.ErrNotFound
	}
	if _, done := f.vectors[id]; done {
		return domain.ErrNotFound
	}
	f.vectors[id] = vec
	return nil
}

func (f *fakeStore) BumpHot(_ context.Context, s domain.Scope, n int64) error {
	f.hot[s] += int(n)
	return nil
}

type fakeEmbedder struct {
	calls int
	fail  bool
	// poison is a text the endpoint always refuses.
	poison string
}

func (e *fakeEmbedder) Model() string { return "test" }
func (e *fakeEmbedder) Dim() int      { return 2 }
func (e *fakeEmbedder) Embed(_ context.Context, _ llm.Kind, texts []string) ([][]float32, error) {
	e.calls++
	if e.fail || e.poison != "" && slices.Contains(texts, e.poison) {
		return nil, errors.New("boom")
	}
	out := make([][]float32, len(texts))
	for i := range texts {
		out[i] = []float32{1, 0}
	}
	return out, nil
}

func TestBackfillEmbedsEveryFactAndBumpsOncePerUser(t *testing.T) {
	st := newFakeStore()
	a := domain.Scope{TenantID: "t1", UserID: "u1"}
	b := domain.Scope{TenantID: "t1", UserID: "u2"}
	st.add(a, "f1", "one")
	st.add(a, "f2", "two")
	st.add(b, "f3", "three")

	emb := &fakeEmbedder{}
	w := New(st, emb, 2)
	res, err := w.Backfill(context.Background())
	if err != nil {
		t.Fatalf("Backfill: %v", err)
	}
	if res.Embedded != 3 || res.Failed != 0 {
		t.Fatalf("result = %+v", res)
	}
	if len(st.vectors) != 3 {
		t.Fatalf("vectors = %d, want 3", len(st.vectors))
	}
	if st.hot[a] != 1 || st.hot[b] != 1 {
		t.Fatalf("hot bumps = %v, want one per user", st.hot)
	}
	if emb.calls != 2 {
		t.Fatalf("embed calls = %d, want 2 batches", emb.calls)
	}
}

func TestBackfillStopsWhenQueueDrains(t *testing.T) {
	st := newFakeStore()
	scope := domain.Scope{TenantID: "t", UserID: "u"}
	st.add(scope, "f1", "one")
	w := New(st, &fakeEmbedder{}, 10)
	if _, err := w.Backfill(context.Background()); err != nil {
		t.Fatalf("first pass: %v", err)
	}
	res, err := w.Backfill(context.Background())
	if err != nil {
		t.Fatalf("second pass: %v", err)
	}
	if res.Embedded != 0 {
		t.Fatalf("second pass embedded %d", res.Embedded)
	}
}

func TestBackfillSkipsForgottenFacts(t *testing.T) {
	st := newFakeStore()
	scope := domain.Scope{TenantID: "t", UserID: "u"}
	st.add(scope, "gone", "text")
	delete(st.owner, "gone") // forgotten between claim and read
	w := New(st, &fakeEmbedder{}, 10)
	res, err := w.Backfill(context.Background())
	if err != nil {
		t.Fatalf("Backfill: %v", err)
	}
	if res.Embedded != 0 || len(st.vectors) != 0 {
		t.Fatalf("forgotten fact produced %+v", res)
	}
}

func TestBackfillWithoutEmbedderFails(t *testing.T) {
	w := New(newFakeStore(), nil, 1)
	if _, err := w.Backfill(context.Background()); err == nil {
		t.Fatal("want an error without an embedder")
	}
}

// stickyStore returns the same pending item on every call, like a real store
// does for a fact whose embed keeps failing.
type stickyStore struct{ *fakeStore }

func (s stickyStore) PendingEmbeddings(_ context.Context, limit int) ([]domain.WorkItem, error) {
	return append([]domain.WorkItem(nil), s.pending...), nil
}

func TestBackfillStopsWhenEveryEmbedFails(t *testing.T) {
	st := newFakeStore()
	st.add(domain.Scope{TenantID: "t", UserID: "u"}, "f1", "one")
	emb := &fakeEmbedder{fail: true}
	res, err := New(stickyStore{st}, emb, 10).Backfill(context.Background())
	if err != nil {
		t.Fatalf("Backfill: %v", err)
	}
	if res.Embedded != 0 || res.Failed != 1 {
		t.Fatalf("result = %+v", res)
	}
	if emb.calls != 1 {
		t.Fatalf("embed calls = %d, want 1 (no spin on a failing batch)", emb.calls)
	}
}

func TestOneBadTextDoesNotHoldBackTheOthers(t *testing.T) {
	st := newFakeStore()
	scope := domain.Scope{TenantID: "t", UserID: "u"}
	for _, text := range []string{"bad", "one", "two"} {
		st.add(scope, text, text)
	}
	res, err := New(st, &fakeEmbedder{poison: "bad"}, 10).Backfill(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Embedded != 2 || res.Failed != 1 || !slices.Equal(st.later, []string{"bad"}) {
		t.Fatalf("result = %+v, deferred = %v", res, st.later)
	}
}

func TestAFailingEndpointIsNotAskedForEveryText(t *testing.T) {
	st := newFakeStore()
	scope := domain.Scope{TenantID: "t", UserID: "u"}
	for _, id := range []string{"1", "2", "3", "4", "5", "6"} {
		st.add(scope, id, "text")
	}
	emb := &fakeEmbedder{fail: true}
	if _, err := New(st, emb, 10).Backfill(context.Background()); err != nil {
		t.Fatal(err)
	}
	if emb.calls != 1+maxFailuresInARow || len(st.later) != maxFailuresInARow {
		t.Fatalf("calls = %d, deferred = %v", emb.calls, st.later)
	}
}
