package vectorsync

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
)

// fakeStore keeps the queue as the database does: one row for each fact, oldest
// first, and a row that a writer holds is not removed.
type fakeStore struct {
	target  domain.VectorTarget
	facts   map[string]bool
	queue   map[string]int64 // fact id to version
	held    map[string]bool
	version int64
	inUse   domain.VectorIndex
}

func (s *fakeStore) add(id string) {
	s.facts[id] = true
	if s.target.Backend != "" {
		s.enqueue(id)
	}
}

func (s *fakeStore) enqueue(id string) {
	s.version++
	s.queue[id] = s.version
}

func (s *fakeStore) VectorTarget(context.Context) (domain.VectorTarget, error) {
	t := s.target
	t.Retired = slices.Clone(t.Retired)
	return t, nil
}

func (s *fakeStore) SetVectorTarget(_ context.Context, backend, collection string) error {
	old := s.target.Backend + "/" + s.target.Collection
	if s.target.Backend != "" && !slices.Contains(s.target.Retired, old) {
		s.target.Retired = append(s.target.Retired, old)
	}
	s.target.Retired = slices.DeleteFunc(s.target.Retired, func(n string) bool { return n == backend+"/"+collection })
	s.target.Backend, s.target.Collection = backend, collection
	clear(s.queue)
	if backend != "" {
		for _, id := range slices.Sorted(maps.Keys(s.facts)) {
			s.enqueue(id)
		}
	}
	return nil
}

func (s *fakeStore) VectorIndexReady(context.Context, string, string) (bool, error) { return true, nil }

func (s *fakeStore) VectorCollectionDropped(_ context.Context, backend, collection string) error {
	s.target.Retired = slices.DeleteFunc(s.target.Retired, func(n string) bool { return n == backend+"/"+collection })
	return nil
}

func (s *fakeStore) EmbeddedFacts(_ context.Context, after string, limit int) ([]string, error) {
	ids := slices.DeleteFunc(slices.Sorted(maps.Keys(s.facts)), func(id string) bool { return id <= after })
	return ids[:min(limit, len(ids))], nil
}

func (s *fakeStore) QueueVectors(_ context.Context, ids []string) error {
	for _, id := range ids {
		if _, queued := s.queue[id]; !queued {
			s.enqueue(id)
		}
	}
	return nil
}

func (s *fakeStore) NextVectorChanges(ctx context.Context, limit int) ([]domain.VectorChange, error) {
	// Ends a worker that would otherwise never return.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var out []domain.VectorChange
	for id, v := range s.queue {
		out = append(out, domain.VectorChange{TenantID: testUser, UserID: testUser, FactID: id, Version: v})
	}
	slices.SortFunc(out, func(a, b domain.VectorChange) int { return cmp.Compare(a.Version, b.Version) })
	return out[:min(limit, len(out))], nil
}

func (s *fakeStore) FactVectors(_ context.Context, _ domain.Scope, ids []string) (map[string][]float32, error) {
	out := map[string][]float32{}
	for _, id := range ids {
		if s.facts[id] {
			out[id] = []float32{1}
		}
	}
	return out, nil
}

func (s *fakeStore) FinishVectorChanges(_ context.Context, done []domain.VectorChange) error {
	for _, c := range done {
		if s.queue[c.FactID] == c.Version && !s.held[c.FactID] {
			delete(s.queue, c.FactID)
		}
	}
	return nil
}

func (s *fakeStore) BumpHot(context.Context, domain.Scope, int64) error { return nil }

func (s *fakeStore) UseVectorIndex(idx domain.VectorIndex, _ string) { s.inUse = idx }

// fakeIndex holds ids by collection.
type fakeIndex struct {
	collections map[string]map[string]bool
	upserts     int
	onUpsert    func()
}

func (f *fakeIndex) Backend() string { return "qdrant" }

func (f *fakeIndex) Exists(_ context.Context, c string) (bool, error) {
	_, ok := f.collections[c]
	return ok, nil
}

func (f *fakeIndex) Create(_ context.Context, c string, _ int) error {
	f.collections[c] = map[string]bool{}
	return nil
}

func (f *fakeIndex) Drop(_ context.Context, c string) error {
	delete(f.collections, c)
	return nil
}

func (f *fakeIndex) Upsert(_ context.Context, c string, points []domain.VectorPoint) error {
	f.upserts++
	for _, p := range points {
		f.collections[c][p.ID] = true
	}
	if f.onUpsert != nil {
		f.onUpsert()
	}
	return nil
}

func (f *fakeIndex) Delete(_ context.Context, c string, ids []string) error {
	for _, id := range ids {
		delete(f.collections[c], id)
	}
	return nil
}

func (f *fakeIndex) Search(context.Context, string, string, []float32, int) ([]string, error) {
	return nil, errors.New("not used by the worker")
}

func (f *fakeIndex) Present(_ context.Context, c string, ids []string) ([]string, error) {
	return slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return !f.collections[c][id] }), nil
}

func (f *fakeIndex) Count(_ context.Context, c string) (int, error) {
	return len(f.collections[c]), nil
}

const (
	testUser       = "11111111-1111-1111-1111-111111111111"
	testNamespace  = "onemem_mine_"
	testCollection = testNamespace + "v1_1"
)

type fixture struct {
	store  *fakeStore
	index  *fakeIndex
	worker *Worker
	logs   *bytes.Buffer
}

func newFixture() fixture {
	f := fixture{
		store: &fakeStore{facts: map[string]bool{}, queue: map[string]int64{}, held: map[string]bool{}},
		index: &fakeIndex{collections: map[string]map[string]bool{}},
		logs:  &bytes.Buffer{},
	}
	f.worker = New(f.store, f.index, testNamespace, testCollection, 1)
	f.worker.log = slog.New(slog.NewTextHandler(f.logs, nil))
	return f
}

func (f fixture) sync(t *testing.T, limit time.Duration) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	return f.worker.Sync(ctx)
}

// built is a fixture whose copy is complete and in use.
func built(t *testing.T) fixture {
	t.Helper()
	f := newFixture()
	if err := f.sync(t, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestAHeldRowDoesNotMakeTheWorkerSpin(t *testing.T) {
	f := built(t)
	f.store.add("a")
	f.store.held["a"] = true
	if err := f.sync(t, 2*time.Second); err != nil {
		t.Fatalf("sync = %v after %d upserts", err, f.index.upserts)
	}
	if f.index.upserts > 2 {
		t.Fatalf("%d upserts for one held row", f.index.upserts)
	}
	if len(f.store.queue) != 1 {
		t.Fatalf("queue = %v, want the held row to stay", f.store.queue)
	}
}

// Rows behind a whole held batch were never sent, so the copy is not complete.
func TestAHeldBatchNeitherSpinsNorPutsAnIncompleteCopyInUse(t *testing.T) {
	f := newFixture()
	for i := range batchSize + 10 {
		id := fmt.Sprintf("%04d", i)
		f.store.add(id)
		if i < batchSize {
			f.store.held[id] = true
		}
	}
	if err := f.sync(t, 2500*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("sync = %v, want it to wait for the writer", err)
	}
	if f.index.upserts > 4 {
		t.Fatalf("%d upserts in 2.5s for a held batch", f.index.upserts)
	}
	if f.store.inUse != nil {
		t.Fatal("a copy that lacks rows is in use")
	}

	clear(f.store.held)
	if err := f.sync(t, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if got := len(f.index.collections[testCollection]); got != batchSize+10 || f.store.inUse == nil {
		t.Fatalf("copied %d, in use %t", got, f.store.inUse != nil)
	}
}

func TestTheFirstBuildFinishesUnderSteadyWrites(t *testing.T) {
	f := newFixture()
	f.store.add("0000")
	n := 0
	f.index.onUpsert = func() {
		n++
		f.store.add(fmt.Sprintf("%04d", n))
	}
	if err := f.sync(t, 2*time.Second); err != nil {
		t.Fatalf("sync = %v after %d upserts", err, f.index.upserts)
	}
	if f.store.inUse == nil {
		t.Fatal("the copy is not in use")
	}
}

// look makes the worker prepare the copy again, as it does every minute.
func (f fixture) look(t *testing.T) {
	t.Helper()
	f.worker.seen = time.Time{}
	if err := f.sync(t, 5*time.Second); err != nil {
		t.Fatal(err)
	}
}

func TestACollectionLeftAloneIsReportedOnce(t *testing.T) {
	f := newFixture()
	other := []string{"qdrant/onemem_theirs_v1_1", "milvus/" + testNamespace + "v1_1"}
	f.store.target.Retired = slices.Clone(other)
	f.index.collections["onemem_theirs_v1_1"] = map[string]bool{"b": true}
	f.look(t)
	f.look(t)

	if _, ok := f.index.collections["onemem_theirs_v1_1"]; !ok {
		t.Fatal("a collection of another name was dropped")
	}
	if !slices.Equal(f.store.target.Retired, other) {
		t.Fatalf("retired = %v", f.store.target.Retired)
	}
	logs := f.logs.String()
	for _, name := range []string{"onemem_theirs_v1_1", "backend=milvus"} {
		if got := strings.Count(logs, name); got != 1 {
			t.Fatalf("%q is reported %d times:\n%s", name, got, logs)
		}
	}
	if !strings.Contains(logs, "only if no other server uses it") {
		t.Fatalf("the warning may make the operator delete a collection in use:\n%s", logs)
	}
}

// The same symptom follows from lost data and from a changed URL, and in the
// second case the old server keeps the vectors.
func TestAMissingCollectionWarnsAboutAChangedURL(t *testing.T) {
	f := built(t)
	if strings.Contains(f.logs.String(), "ONEMEM_VECTOR_URL") {
		t.Fatalf("a first build is not a lost copy:\n%s", f.logs.String())
	}
	for range 2 {
		clear(f.index.collections)
		f.look(t)
	}
	if got := strings.Count(f.logs.String(), "ONEMEM_VECTOR_URL"); got != 1 {
		t.Fatalf("warned %d times:\n%s", got, f.logs.String())
	}
}
