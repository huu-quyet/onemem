package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/huu-quyet/onemem/internal/domain"
)

// externalIndex is the vector copy that proposes facts to a semantic search.
type externalIndex struct {
	index      domain.VectorIndex
	collection string
}

// overfetch is how many candidates are asked for each wanted fact. The copy knows
// the owner only, so facts that are closed, of another kind or of another project
// are dropped here.
const (
	overfetch         = 4
	maxIndexCandidate = 1000
)

// UseVectorIndex sends semantic fact searches to a complete copy. A nil index
// returns to pgvector.
func (s *Store) UseVectorIndex(idx domain.VectorIndex, collection string) {
	if idx == nil {
		s.external.Store(nil)
		return
	}
	s.external.Store(&externalIndex{index: idx, collection: collection})
}

// externalFacts asks the copy for candidates and lets PostgreSQL decide. The
// rows are filtered and scored exactly as without a copy, so a copy that is
// stale or wrong can hide a fact but never show one.
func (s *Store) externalFacts(ctx context.Context, x *externalIndex, scope domain.Scope, q domain.Query, vec []float32) ([]domain.FactHit, error) {
	owner, err := domain.VectorOwner(scope)
	if err != nil {
		return nil, err
	}
	for ask := q.Limit * overfetch; ; ask = maxIndexCandidate {
		ask = min(ask, maxIndexCandidate)
		ids, err := x.index.Search(ctx, x.collection, owner, vec, ask)
		if err != nil {
			return nil, err
		}
		if len(ids) == 0 {
			return nil, nil
		}
		hits, err := s.factsByVector(ctx, scope, q, vec, ids)
		if err != nil || len(hits) >= q.Limit || len(ids) < ask {
			return hits, err
		}
		// A full page that the filters emptied may hide matches further down.
		if ask == maxIndexCandidate {
			return s.factsByVector(ctx, scope, q, vec, nil)
		}
	}
}

// VectorTarget reads which copy the database queues changes for.
func (s *Store) VectorTarget(ctx context.Context) (domain.VectorTarget, error) {
	return readVectorTarget(ctx, s.pool)
}

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func readVectorTarget(ctx context.Context, db rowQuerier) (domain.VectorTarget, error) {
	var t domain.VectorTarget
	if err := db.QueryRow(ctx, `SELECT backend, collection, ready, retired FROM onemem.vector_index_state WHERE id = 'default'`).
		Scan(&t.Backend, &t.Collection, &t.Ready, &t.Retired); err != nil {
		return t, fmt.Errorf("read the vector index state: %w", err)
	}
	return t, nil
}

// IsNotMigrated reports that a query failed because the schema has no such table
// yet.
func IsNotMigrated(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42P01"
}

// SetVectorTarget queues every stored vector for a new, empty copy. An empty
// backend stops queueing.
func (s *Store) SetVectorTarget(ctx context.Context, backend, collection string) error {
	_, err := s.pool.Exec(ctx, `SELECT onemem.set_vector_index($1, $2)`, backend, collection)
	return err
}

// VectorCollectionDropped records that a retired collection is gone.
func (s *Store) VectorCollectionDropped(ctx context.Context, backend, collection string) error {
	_, err := s.pool.Exec(ctx, `SELECT onemem.vector_index_dropped($1, $2)`, backend, collection)
	return err
}

// QueueVectors queues facts that the copy turned out to lack.
func (s *Store) QueueVectors(ctx context.Context, ids []string) error {
	_, err := s.pool.Exec(ctx, `SELECT onemem.queue_vectors($1::uuid[])`, ids)
	return err
}

// EmbeddedFacts pages through the ids of every stored fact vector, across tenants.
func (s *Store) EmbeddedFacts(ctx context.Context, after string, limit int) ([]string, error) {
	return readEmbeddedFacts(ctx, s.pool, after, limit)
}

type rowsQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func readEmbeddedFacts(ctx context.Context, db rowsQuerier, after string, limit int) ([]string, error) {
	rows, err := db.Query(ctx, `SELECT fact_id FROM onemem.embedded_facts($1, $2)`, after, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// VectorIndexReady records that the copy is complete. It is false when the target
// changed meanwhile.
func (s *Store) VectorIndexReady(ctx context.Context, backend, collection string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT onemem.vector_index_ready($1, $2)`, backend, collection).Scan(&ok)
	return ok, err
}

// NextVectorChanges reads the facts whose copy may be stale, oldest first.
func (s *Store) NextVectorChanges(ctx context.Context, limit int) ([]domain.VectorChange, error) {
	rows, err := s.pool.Query(ctx, `SELECT tenant_id, user_id, fact_id, version FROM onemem.next_vector_changes($1)`, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[domain.VectorChange])
}

// FactVectors reads the vectors that the user's facts have now. A fact without one
// is absent. Closed facts are included: a question about the past may need them.
func (s *Store) FactVectors(ctx context.Context, scope domain.Scope, ids []string) (map[string][]float32, error) {
	out := make(map[string][]float32, len(ids))
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id::text, embedding::real[] FROM onemem.memory_facts
			 WHERE tenant_id = $1 AND user_id = $2 AND id = ANY($3::uuid[]) AND embedding IS NOT NULL`,
			scope.TenantID, scope.UserID, ids)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var vec []float32
			if err := rows.Scan(&id, &vec); err != nil {
				return err
			}
			out[id] = vec
		}
		return rows.Err()
	})
	return out, err
}

// FinishVectorChanges removes the changes that reached the copy. One that was
// queued again since keeps its place.
func (s *Store) FinishVectorChanges(ctx context.Context, done []domain.VectorChange) error {
	ids, versions := make([]string, len(done)), make([]int64, len(done))
	for i, c := range done {
		ids[i], versions[i] = c.FactID, c.Version
	}
	_, err := s.pool.Exec(ctx, `SELECT onemem.finish_vector_changes($1::uuid[], $2)`, ids, versions)
	return err
}

// VectorQueue is how far the copy is behind.
type VectorQueue struct {
	Waiting int64
	Oldest  time.Duration
}

func readVectorQueue(ctx context.Context, db rowQuerier) (VectorQueue, error) {
	var q VectorQueue
	var seconds float64
	err := db.QueryRow(ctx, `SELECT waiting, oldest_seconds FROM onemem.vector_queue()`).Scan(&q.Waiting, &seconds)
	q.Oldest = time.Duration(seconds * float64(time.Second))
	return q, err
}

// VectorQueue counts the changes that wait across all tenants.
func (s *Store) VectorQueue(ctx context.Context) (VectorQueue, error) {
	return readVectorQueue(ctx, s.pool)
}

// VectorState reads the target and the queue as the owner.
func (a *Admin) VectorState(ctx context.Context) (domain.VectorTarget, VectorQueue, error) {
	t, err := readVectorTarget(ctx, a.conn)
	if err != nil {
		return t, VectorQueue{}, err
	}
	q, err := readVectorQueue(ctx, a.conn)
	return t, q, err
}

// EmbeddedFacts pages through the ids of every stored fact vector.
func (a *Admin) EmbeddedFacts(ctx context.Context, after string, limit int) ([]string, error) {
	return readEmbeddedFacts(ctx, a.conn, after, limit)
}

// ForgetVectorTarget makes the next server start build the copy from nothing.
func (a *Admin) ForgetVectorTarget(ctx context.Context, dsn string) error {
	held, err := ServeLockHeld(ctx, dsn)
	if err != nil {
		return err
	}
	if held {
		return errors.New("a onemem serve process holds the database lock; stop it first")
	}
	_, err = a.conn.Exec(ctx, `SELECT onemem.set_vector_index('', '')`)
	return err
}
