// Package vectorsync keeps an external vector index equal to the fact vectors in
// the store. The store queues every change in the transaction that makes it; the
// worker sends what the fact looks like when it is sent, so the order in which
// changes arrive does not matter and sending one twice is harmless.
package vectorsync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
)

// Store is what the worker needs of the database.
type Store interface {
	VectorTarget(ctx context.Context) (domain.VectorTarget, error)
	SetVectorTarget(ctx context.Context, backend, collection string) error
	VectorIndexReady(ctx context.Context, backend, collection string) (bool, error)
	VectorCollectionDropped(ctx context.Context, backend, collection string) error
	EmbeddedFacts(ctx context.Context, after string, limit int) ([]string, error)
	QueueVectors(ctx context.Context, ids []string) error
	NextVectorChanges(ctx context.Context, limit int) ([]domain.VectorChange, error)
	FactVectors(ctx context.Context, s domain.Scope, ids []string) (map[string][]float32, error)
	FinishVectorChanges(ctx context.Context, done []domain.VectorChange) error
	BumpHot(ctx context.Context, s domain.Scope, n int64) error
	// UseVectorIndex sends semantic searches to the copy, or back to the
	// database when idx is nil.
	UseVectorIndex(idx domain.VectorIndex, collection string)
}

const (
	batchSize  = 256
	pollEvery  = time.Second
	maxBackoff = time.Minute
	// lookEvery is how often an idle worker makes sure that the copy still exists.
	// Nothing else would notice that it was deleted while no fact changes.
	lookEvery = time.Minute
)

// Worker maintains one copy. Only the holder of the serve lock may run one.
type Worker struct {
	store      Store
	index      domain.VectorIndex
	namespace  string
	collection string
	dim        int
	log        *slog.Logger
	// seen is when the copy was last known to exist. A failure clears it, because
	// a server that came back may have lost its data.
	seen time.Time
	// compared is set once every stored vector was found in the copy.
	compared bool
	inUse    bool
	// warned holds what was already reported, so that a look every minute does not
	// repeat it.
	warned map[string]bool
}

// New builds the worker of one collection. namespace is the part of the name that
// belongs to this database alone.
func New(st Store, idx domain.VectorIndex, namespace, collection string, dim int) *Worker {
	return &Worker{store: st, index: idx, namespace: namespace, collection: collection, dim: dim, log: slog.Default(), warned: map[string]bool{}}
}

// Run copies changes until ctx ends. A failure is retried for ever, at most once a
// minute, and logged once.
func (w *Worker) Run(ctx context.Context) error {
	wait, failing := pollEvery, false
	for {
		switch err := w.Sync(ctx); {
		case ctx.Err() != nil:
			return nil
		case err != nil:
			w.seen, w.compared = time.Time{}, false
			wait = min(wait*2, maxBackoff)
			if !failing {
				w.log.Warn("vector index is behind", "backend", w.index.Backend(), "err", err)
			}
			failing = true
		default:
			if failing {
				w.log.Info("vector index caught up", "backend", w.index.Backend())
			}
			wait, failing = pollEvery, false
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
	}
}

// Sync copies what is queued. Until the copy was compared with the database once,
// pgvector answers: either side may have been restored from a backup.
func (w *Worker) Sync(ctx context.Context) error {
	if time.Since(w.seen) > lookEvery {
		if err := w.prepare(ctx); err != nil {
			return err
		}
		w.seen = time.Now()
	}
	if err := w.drain(ctx); err != nil {
		return err
	}
	if !w.compared {
		if err := w.reconcile(ctx); err != nil {
			return err
		}
		w.compared = true
	}
	return w.use(ctx)
}

// drain sends queued changes. It returns once everything that was queued when it
// last read the queue has been sent. A row that a writer holds stays queued.
func (w *Worker) drain(ctx context.Context) error {
	var last []domain.VectorChange
	// Under steady writes the queue never empties, so a batch that is not full ends
	// the work. The second one picks up what changed while the first was sent.
	for short := 0; short < 2; {
		changes, err := w.store.NextVectorChanges(ctx, batchSize)
		if err != nil || len(changes) == 0 {
			return err
		}
		if len(changes) < batchSize {
			short++
		} else if slices.Equal(changes, last) {
			// Writers hold a whole batch, and the rows behind it are not sent yet.
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(pollEvery):
			}
		}
		if err := w.send(ctx, changes); err != nil {
			return err
		}
		last = changes
	}
	return nil
}

// reconcile sends what the copy lacks. Vectors without a fact cannot be named, so
// a copy that keeps some is built again. Facts written meanwhile look the same,
// which is why it takes several looks.
func (w *Worker) reconcile(ctx context.Context) error {
	const looks = 3
	for look := 1; ; look++ {
		d, err := Compare(ctx, w.store, w.index, w.collection, func(missing []string) error {
			return w.store.QueueVectors(ctx, missing)
		})
		if err != nil {
			return err
		}
		if d.Missing > 0 {
			w.log.Warn("the vector index lacked facts; sending them", "facts", d.Missing)
		}
		if d.Missing == 0 && d.Extra <= 0 {
			return nil
		}
		if look == looks && d.Extra > 0 {
			w.log.Warn("the vector index holds vectors of facts that are gone; building it again", "vectors", d.Extra)
			if err := w.build(ctx); err != nil {
				return err
			}
			return w.drain(ctx)
		}
		if err := w.drain(ctx); err != nil {
			return err
		}
		if look == looks {
			return nil
		}
	}
}

// Difference is what a comparison of ids found. Missing are stored and not copied;
// Extra are copied and not stored.
type Difference struct{ Stored, Copied, Missing, Extra int }

// Compare looks up every stored vector in the copy, by id. onMissing may be nil.
func Compare(ctx context.Context, st interface {
	EmbeddedFacts(ctx context.Context, after string, limit int) ([]string, error)
}, idx domain.VectorIndex, collection string, onMissing func([]string) error) (Difference, error) {
	var d Difference
	for after := ""; ; {
		ids, err := st.EmbeddedFacts(ctx, after, 500)
		if err != nil {
			return d, err
		}
		if len(ids) == 0 {
			break
		}
		after = ids[len(ids)-1]
		d.Stored += len(ids)
		found, err := idx.Present(ctx, collection, ids)
		if err != nil {
			return d, err
		}
		if len(found) == len(ids) {
			continue
		}
		present := make(map[string]bool, len(found))
		for _, id := range found {
			present[id] = true
		}
		missing := slices.DeleteFunc(ids, func(id string) bool { return present[id] })
		d.Missing += len(missing)
		if onMissing != nil {
			if err := onMissing(missing); err != nil {
				return d, err
			}
		}
	}
	var err error
	d.Copied, err = idx.Count(ctx, collection)
	d.Extra = d.Copied - (d.Stored - d.Missing)
	return d, err
}

func (w *Worker) targets(t domain.VectorTarget) bool {
	return t.Backend == w.index.Backend() && t.Collection == w.collection
}

// prepare makes sure that the copy exists and that replaced ones do not.
func (w *Worker) prepare(ctx context.Context) error {
	t, err := w.store.VectorTarget(ctx)
	if err != nil {
		return err
	}
	exists := false
	if w.targets(t) {
		if exists, err = w.index.Exists(ctx, w.collection); err != nil {
			return err
		}
		if !exists {
			w.warnOnce("missing", "the vector index lacks the collection that the database names; building it again. "+
				"If ONEMEM_VECTOR_URL changed, the old server still holds a copy that forgetting no longer reaches",
				"backend", w.index.Backend(), "collection", w.collection)
		}
	}
	if !exists {
		if err := w.build(ctx); err != nil {
			return err
		}
		if t, err = w.store.VectorTarget(ctx); err != nil {
			return err
		}
	}
	for _, name := range t.Retired {
		backend, collection, _ := strings.Cut(name, "/")
		// Another backend or name may belong to somebody else: a restored copy of a
		// database still names the collection of the original.
		if backend != w.index.Backend() || !strings.HasPrefix(collection, w.namespace) {
			w.warnOnce(name, "leaving a collection that this database used before, because another server may use it. "+
				"Forgetting no longer reaches it: delete it only if no other server uses it",
				"backend", backend, "collection", collection)
			continue
		}
		if err := w.index.Drop(ctx, collection); err != nil {
			return err
		}
		if err := w.store.VectorCollectionDropped(ctx, backend, collection); err != nil {
			return err
		}
	}
	return nil
}

// warnOnce reports each key once in the life of the process.
func (w *Worker) warnOnce(key, msg string, args ...any) {
	if !w.warned[key] {
		w.warned[key] = true
		w.log.Warn(msg, args...)
	}
}

// build starts an empty copy. The database names it only once it exists, and names
// none before that, so an interrupted build is repeated from the start.
func (w *Worker) build(ctx context.Context) error {
	w.inUse = false
	w.store.UseVectorIndex(nil, "")
	if err := w.store.SetVectorTarget(ctx, "", ""); err != nil {
		return fmt.Errorf("leave the vector index: %w", err)
	}
	if err := w.index.Create(ctx, w.collection, w.dim); err != nil {
		return err
	}
	if err := w.store.SetVectorTarget(ctx, w.index.Backend(), w.collection); err != nil {
		return fmt.Errorf("switch the vector index: %w", err)
	}
	w.log.Info("building the vector index; pgvector answers until it is complete", "backend", w.index.Backend(), "collection", w.collection)
	return nil
}

func (w *Worker) use(ctx context.Context) error {
	if w.inUse {
		return nil
	}
	ok, err := w.store.VectorIndexReady(ctx, w.index.Backend(), w.collection)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("the vector index target changed while it was built")
	}
	w.inUse = true
	w.store.UseVectorIndex(w.index, w.collection)
	w.log.Info("the vector index is complete and in use", "backend", w.index.Backend(), "collection", w.collection)
	return nil
}

func (w *Worker) send(ctx context.Context, changes []domain.VectorChange) error {
	byUser := map[domain.Scope][]string{}
	for _, c := range changes {
		scope := domain.Scope{TenantID: c.TenantID, UserID: c.UserID}
		byUser[scope] = append(byUser[scope], c.FactID)
	}
	var points []domain.VectorPoint
	var gone []string
	var grown []domain.Scope
	for scope, ids := range byUser {
		owner, err := domain.VectorOwner(scope)
		if err != nil {
			return err
		}
		vectors, err := w.store.FactVectors(ctx, scope, ids)
		if err != nil {
			return fmt.Errorf("read fact vectors: %w", err)
		}
		for _, id := range ids {
			if vec, ok := vectors[id]; ok {
				points = append(points, domain.VectorPoint{ID: id, Owner: owner, Vector: vec})
			} else {
				gone = append(gone, id)
			}
		}
		if len(vectors) > 0 {
			grown = append(grown, scope)
		}
	}
	if len(gone) > 0 {
		if err := w.index.Delete(ctx, w.collection, gone); err != nil {
			return err
		}
	}
	if len(points) > 0 {
		if err := w.index.Upsert(ctx, w.collection, points); err != nil {
			return err
		}
	}
	// A recall since the vector was stored may have cached an answer without it.
	// While the copy is built, searches do not use it.
	if w.inUse {
		for _, scope := range grown {
			if err := w.store.BumpHot(ctx, scope, 1); err != nil {
				return fmt.Errorf("bump hot epoch: %w", err)
			}
		}
	}
	return w.store.FinishVectorChanges(ctx, changes)
}
