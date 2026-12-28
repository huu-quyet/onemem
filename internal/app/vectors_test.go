package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/adapter/postgres/migrate"
	"github.com/huu-quyet/onemem/internal/adapter/vectorindex"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
	"github.com/huu-quyet/onemem/internal/usecase/vectorsync"
)

// hookedIndex is a real index that a test can break.
type hookedIndex struct {
	domain.VectorIndex
	down         error
	beforeUpsert func()
	upserts      int
	// everybody ignores the owner, as an index with a broken filter would.
	everybody []string
}

func (h *hookedIndex) Exists(ctx context.Context, c string) (bool, error) {
	if h.down != nil {
		return false, h.down
	}
	return h.VectorIndex.Exists(ctx, c)
}

func (h *hookedIndex) Upsert(ctx context.Context, c string, p []domain.VectorPoint) error {
	if h.down != nil {
		return h.down
	}
	if f := h.beforeUpsert; f != nil {
		h.beforeUpsert = nil
		f()
	}
	h.upserts++
	return h.VectorIndex.Upsert(ctx, c, p)
}

func (h *hookedIndex) Search(ctx context.Context, c, owner string, vec []float32, limit int) ([]string, error) {
	if h.down != nil {
		return nil, h.down
	}
	if h.everybody != nil {
		return h.everybody, nil
	}
	return h.VectorIndex.Search(ctx, c, owner, vec, limit)
}

type copyTest struct {
	*testing.T
	db         *sql.DB
	dsn        string
	st         *postgres.Store
	idx        *hookedIndex
	worker     *vectorsync.Worker
	collection string
	mine       domain.Scope
	theirs     domain.Scope
}

const testDim = 1024

func eachBackend(t *testing.T, test func(c *copyTest)) {
	for backend, variable := range map[string]string{
		vectorindex.Qdrant: "ONEMEM_TEST_QDRANT_URL", vectorindex.Milvus: "ONEMEM_TEST_MILVUS_URL",
	} {
		t.Run(backend, func(t *testing.T) {
			url := os.Getenv(variable)
			if url == "" {
				t.Skip(variable + " is not set")
			}
			idx, err := vectorindex.New(vectorindex.Options{Backend: backend, URL: url, SearchTimeout: 10 * time.Second})
			if err != nil {
				t.Fatal(err)
			}
			dsn := testpg.DSN(t)
			st, err := postgres.Open(context.Background(), dsn)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(st.Close)
			c := &copyTest{T: t, db: testpg.SQL(t, dsn), dsn: dsn, st: st, idx: &hookedIndex{VectorIndex: idx},
				collection: "onemem_test_" + strings.ReplaceAll(uuid.NewString(), "-", "") + "_v1"}
			t.Cleanup(func() { _ = idx.Drop(context.Background(), c.collection) })
			c.mine, c.theirs = c.newUser(), c.newUser()
			c.worker = c.newWorker(c.collection)
			test(c)
		})
	}
}

func (c *copyTest) newWorker(collection string) *vectorsync.Worker {
	namespace, _, _ := strings.Cut(c.collection, "_v1")
	return vectorsync.New(c.st, c.idx, namespace+"_", collection, testDim)
}

func (c *copyTest) exec(query string, args ...any) {
	c.Helper()
	if _, err := c.db.Exec(query, args...); err != nil {
		c.Fatal(err)
	}
}

func (c *copyTest) newUser() domain.Scope {
	c.Helper()
	s := domain.Scope{TenantID: uuid.NewString(), UserID: uuid.NewString()}
	c.exec(`INSERT INTO tenants (id, slug, name) VALUES ($1, $2, 'T')`, s.TenantID, s.TenantID)
	c.exec(`INSERT INTO users (id, tenant_id, external_ref) VALUES ($1, $2, 'u')`, s.UserID, s.TenantID)
	return s
}

func axis(i int) []float32 {
	v := make([]float32, testDim)
	v[i] = 1
	return v
}

// add stores a fact and its vector the way the embedding worker does.
func (c *copyTest) add(s domain.Scope, statement string, vec []float32) string {
	c.Helper()
	id := uuid.NewString()
	c.exec(`INSERT INTO memory_facts (id, tenant_id, user_id, agent_id, scope, kind, statement, confidence, valid_from, source_event_ids)
		VALUES ($1, $2, $3, 'a', 'user', 'fact', $4, 0.9, now() - interval '1 hour', '{}')`, id, s.TenantID, s.UserID, statement)
	if err := c.st.SetFactEmbedding(context.Background(), s, id, "m", vec); err != nil {
		c.Fatal(err)
	}
	return id
}

func (c *copyTest) sync() {
	c.Helper()
	if err := c.worker.Sync(context.Background()); err != nil {
		c.Fatal(err)
	}
}

func (c *copyTest) recall(s domain.Scope, vec []float32, want ...string) {
	c.Helper()
	hits, err := c.st.RecallFactsVector(context.Background(), s, domain.Query{Limit: 10}, vec)
	if err != nil {
		c.Fatal(err)
	}
	var got []string
	for _, h := range hits {
		got = append(got, h.ID)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		c.Fatalf("recall = %v, want %v", got, want)
	}
}

func (c *copyTest) verify(want vectorsync.Difference) {
	c.Helper()
	ctx := context.Background()
	admin, err := postgres.OpenAdmin(ctx, c.dsn)
	if err != nil {
		c.Fatal(err)
	}
	defer admin.Close(ctx)
	got, err := VerifyVectors(ctx, admin, c.idx)
	if err != nil {
		c.Fatal(err)
	}
	if got.Difference != want {
		c.Fatalf("verify = %+v, want %+v", got.Difference, want)
	}
}

func (c *copyTest) backendInUse() string {
	c.Helper()
	meta, err := c.st.IndexMeta(context.Background())
	if err != nil {
		c.Fatal(err)
	}
	return meta.Backend
}

func TestTheCopyFollowsTheDatabase(t *testing.T) {
	eachBackend(t, func(c *copyTest) {
		ctx := context.Background()
		// Both users hold the same vector, stored before there was a copy.
		a := c.add(c.mine, "a", axis(0))
		b := c.add(c.theirs, "b", axis(0))
		if c.backendInUse() != "" {
			c.Fatal("a copy is in use before one was built")
		}
		c.sync()
		if c.backendInUse() != c.idx.Backend() {
			c.Fatal("the complete copy is not in use")
		}
		c.recall(c.mine, axis(0), a)
		c.recall(c.theirs, axis(0), b)
		c.verify(vectorsync.Difference{Stored: 2, Copied: 2})

		// Not copied yet, so not found; then copied, and caches forget the answer.
		_, before, err := c.st.Epochs(ctx, c.mine)
		if err != nil {
			c.Fatal(err)
		}
		a2 := c.add(c.mine, "a2", axis(1))
		c.recall(c.mine, axis(0), a)
		_, stored, _ := c.st.Epochs(ctx, c.mine)
		c.sync()
		c.recall(c.mine, axis(0), a, a2)
		if _, after, _ := c.st.Epochs(ctx, c.mine); after <= stored || stored < before {
			c.Fatalf("hot epoch %d, %d, %d: the copied fact stays behind a cached answer", before, stored, after)
		}

		// A closed fact stays in the copy for questions about the past, and the
		// database hides it at once.
		c.exec(`UPDATE memory_facts SET valid_to = now() WHERE id = $1`, a2)
		c.recall(c.mine, axis(0), a)

		if _, err := c.st.Forget(ctx, c.mine, domain.ForgetSelector{FactIDs: []string{a}}, false); err != nil {
			c.Fatal(err)
		}
		c.recall(c.mine, axis(0))
		c.sync()
		if left, err := c.idx.Present(ctx, c.collection, []string{a}); err != nil || len(left) != 0 {
			c.Fatalf("a forgotten fact is still in the copy: %v, %v", left, err)
		}

		// Cascades reach the copy too.
		c.exec(`DELETE FROM tenants WHERE id = $1`, c.theirs.TenantID)
		c.sync()
		if left, err := c.idx.Present(ctx, c.collection, []string{b}); err != nil || len(left) != 0 {
			c.Fatalf("a deleted tenant is still in the copy: %v, %v", left, err)
		}
	})
}

func TestABrokenOwnerFilterLeaksNothing(t *testing.T) {
	eachBackend(t, func(c *copyTest) {
		a := c.add(c.mine, "a", axis(0))
		b := c.add(c.theirs, "b", axis(0))
		c.sync()
		c.idx.everybody = []string{b, a}
		c.recall(c.mine, axis(0), a)
		c.recall(c.theirs, axis(0), b)
	})
}

func TestForgettingWhileTheVectorIsSentRemovesIt(t *testing.T) {
	eachBackend(t, func(c *copyTest) {
		ctx := context.Background()
		c.sync()
		a := c.add(c.mine, "a", axis(0))
		c.idx.beforeUpsert = func() {
			if _, err := c.st.Forget(ctx, c.mine, domain.ForgetSelector{FactIDs: []string{a}}, false); err != nil {
				c.Error(err)
			}
		}
		c.sync()
		if left, err := c.idx.Present(ctx, c.collection, []string{a}); err != nil || len(left) != 0 {
			c.Fatalf("present = %v, %v", left, err)
		}
	})
}

// A queued row that an open write holds cannot be finished. The worker sends it
// and comes back later instead of sending it again and again.
func TestAnOpenWriteDoesNotMakeTheWorkerSpin(t *testing.T) {
	eachBackend(t, func(c *copyTest) {
		c.sync()
		a := c.add(c.mine, "a", axis(0))
		tx, err := c.db.Begin()
		if err != nil {
			c.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.Exec(`UPDATE memory_facts SET embedding = (SELECT ('[0,1' || repeat(',0', $2 - 2) || ']')::public.vector) WHERE id = $1`, a, testDim); err != nil {
			c.Fatal(err)
		}

		c.idx.upserts = 0
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := c.worker.Sync(ctx); err != nil {
			c.Fatalf("sync = %v after %d upserts", err, c.idx.upserts)
		}
		if c.idx.upserts > 2 {
			c.Fatalf("%d upserts for one held row", c.idx.upserts)
		}

		if err := tx.Commit(); err != nil {
			c.Fatal(err)
		}
		c.sync()
		c.recall(c.mine, axis(1), a)
		if q, err := c.st.VectorQueue(context.Background()); err != nil || q.Waiting != 0 {
			c.Fatalf("queue = %+v, %v", q, err)
		}
	})
}

// A server that was upgraded before "onemem migrate" ran has to start, so that
// /readyz can say what is wrong. Nothing listens at the index address: the server
// must not depend on it either.
func TestServeStartsOnASchemaThatLacksTheVectorState(t *testing.T) {
	for _, backend := range []string{"pgvector", vectorindex.Qdrant} {
		t.Run(backend, func(t *testing.T) { serveFirstMigrationOnly(t, backend) })
	}
}

func serveFirstMigrationOnly(t *testing.T, backend string) {
	dsn := testpg.EmptyDSN(t)
	// Builds the template under its lock, so that this test does not create the
	// roles, which all databases share, while another one does.
	testpg.DSN(t)
	files, err := migrate.Files()
	if err != nil {
		t.Fatal(err)
	}
	db := testpg.SQL(t, dsn)
	if _, err := db.Exec(files[0].Body); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO onemem.schema_migrations (version, checksum) VALUES ($1, $2)`,
		files[0].Version, files[0].Checksum); err != nil {
		t.Fatal(err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	t.Setenv("ONEMEM_AUTH_MODE", "embedded")
	t.Setenv("ONEMEM_CACHE_DIR", t.TempDir())
	t.Setenv("ONEMEM_DATA_DIR", t.TempDir())
	t.Setenv("ONEMEM_VECTOR_BACKEND", backend)
	if backend != "pgvector" {
		t.Setenv("ONEMEM_VECTOR_URL", "http://127.0.0.1:1")
	}
	cfg, err := config.Load(config.Overrides{ListenAddr: addr, DBURL: dsn})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Serve(ctx, Options{Config: cfg, Policy: policy.Default(), PolicyVersion: "test"})
	}()

	var ready struct {
		Checks map[string]string `json:"checks"`
	}
	eventually(t, "server answers", func() bool {
		select {
		case err := <-done:
			t.Fatalf("Serve = %v", err)
		default:
		}
		resp, err := http.Get("http://" + addr + "/readyz")
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == http.StatusServiceUnavailable && json.NewDecoder(resp.Body).Decode(&ready) == nil
	})
	if ready.Checks["schema"] != "stale" {
		t.Fatalf("checks = %v, want schema: stale", ready.Checks)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve = %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Serve did not stop")
	}
}

func TestAnIndexThatIsDownLosesNoChange(t *testing.T) {
	eachBackend(t, func(c *copyTest) {
		ctx := context.Background()
		a := c.add(c.mine, "a", axis(0))
		c.sync()
		c.idx.down = domain.ErrVectorIndex
		a2 := c.add(c.mine, "a2", axis(0))
		if err := c.worker.Sync(ctx); !errors.Is(err, domain.ErrVectorIndex) {
			c.Fatalf("sync = %v", err)
		}
		if _, err := c.st.RecallFactsVector(ctx, c.mine, domain.Query{Limit: 10}, axis(0)); !errors.Is(err, domain.ErrVectorIndex) {
			c.Fatalf("recall = %v", err)
		}
		if q, err := c.st.VectorQueue(ctx); err != nil || q.Waiting != 1 {
			c.Fatalf("queue = %+v, %v", q, err)
		}
		c.idx.down = nil
		c.sync()
		c.recall(c.mine, axis(0), a, a2)
		if q, err := c.st.VectorQueue(ctx); err != nil || q.Waiting != 0 {
			c.Fatalf("queue = %+v, %v", q, err)
		}
	})
}

func TestALostCopyIsBuiltAgain(t *testing.T) {
	eachBackend(t, func(c *copyTest) {
		ctx := context.Background()
		a := c.add(c.mine, "a", axis(0))
		c.sync()
		if err := c.idx.Drop(ctx, c.collection); err != nil {
			c.Fatal(err)
		}
		c.worker = c.newWorker(c.collection)
		c.sync()
		c.recall(c.mine, axis(0), a)
		c.verify(vectorsync.Difference{Stored: 1, Copied: 1})
	})
}

// "onemem embed init" changes the width, and with it the collection.
func TestANewIndexVersionReplacesTheOldCollection(t *testing.T) {
	eachBackend(t, func(c *copyTest) {
		ctx := context.Background()
		a := c.add(c.mine, "a", axis(0))
		c.sync()
		next := c.collection + "b"
		c.Cleanup(func() { _ = c.idx.Drop(ctx, next) })
		c.worker = c.newWorker(next)
		c.sync()
		c.recall(c.mine, axis(0), a)
		if has, err := c.idx.Exists(ctx, c.collection); err != nil || has {
			c.Fatalf("the old collection still exists: %v, %v", has, err)
		}
	})
}

// The facts nearest to the question can all be hidden. The search looks further
// instead of answering with nothing.
func TestHiddenNeighboursDoNotEmptyTheAnswer(t *testing.T) {
	eachBackend(t, func(c *copyTest) {
		c.exec(`INSERT INTO memory_facts (id, tenant_id, user_id, agent_id, scope, kind, statement, confidence, valid_from, valid_to, source_event_ids, embedding)
			SELECT gen_random_uuid(), $1, $2, 'a', 'user', 'fact', 'old ' || g, 0.9, now() - interval '2 hours', now() - interval '1 hour', '{}',
			       ('[1' || repeat(',0', $3 - 1) || ']')::public.vector FROM generate_series(1, 1200) g`, c.mine.TenantID, c.mine.UserID, testDim)
		vec := axis(0)
		vec[1] = 1
		live := c.add(c.mine, "live", vec)
		c.sync()
		c.recall(c.mine, axis(0), live)
	})
}

func TestLeavingTheIndexStopsTheQueue(t *testing.T) {
	eachBackend(t, func(c *copyTest) {
		ctx := context.Background()
		c.sync()
		if err := c.st.SetVectorTarget(ctx, "", ""); err != nil {
			c.Fatal(err)
		}
		c.st.UseVectorIndex(nil, "")
		a := c.add(c.mine, "a", axis(0))
		c.recall(c.mine, axis(0), a)
		if q, err := c.st.VectorQueue(ctx); err != nil || q.Waiting != 0 {
			c.Fatalf("queue = %+v, %v", q, err)
		}
	})
}

// The copy only proposes facts, so its answers must be those of pgvector, scores
// included. Vectors come in clusters, as those of real sentences do.
func TestTheCopyRanksLikeTheDatabase(t *testing.T) {
	eachBackend(t, func(c *copyTest) {
		ctx := context.Background()
		const facts, clusters, questions = 3000, 40, 50
		rng := rand.New(rand.NewPCG(1, 2))
		near := func(center []float32) []float32 {
			v := make([]float32, testDim)
			for i := range v {
				v[i] = center[i] + float32(rng.NormFloat64())*.6
			}
			return v
		}
		centers := make([][]float32, clusters)
		for i := range centers {
			centers[i] = near(make([]float32, testDim))
		}
		rows := make([]string, facts)
		for i := range rows {
			raw, err := json.Marshal(near(centers[i%clusters]))
			if err != nil {
				c.Fatal(err)
			}
			rows[i] = string(raw)
		}
		for part := range slices.Chunk(rows, 500) {
			c.exec(`INSERT INTO memory_facts (id, tenant_id, user_id, agent_id, scope, kind, statement, confidence, valid_from, source_event_ids, embedding)
				SELECT gen_random_uuid(), $1, $2, 'a', 'user', 'fact', 'f', 0.9, now() - interval '1 hour', '{}', v::public.vector
				  FROM unnest($3::text[]) v`, c.mine.TenantID, c.mine.UserID, part)
		}
		c.exec(`ANALYZE memory_facts`)
		asked := make([][]float32, questions)
		for i := range asked {
			asked[i] = near(centers[i%clusters])
		}
		answers := func() (out [][]domain.FactHit) {
			for _, vec := range asked {
				hits, err := c.st.RecallFactsVector(ctx, c.mine, domain.Query{Limit: 10}, vec)
				if err != nil {
					c.Fatal(err)
				}
				out = append(out, hits)
			}
			return out
		}
		want := answers()
		c.sync()
		got := answers()
		same := 0
		for i := range want {
			scores := map[string]float64{}
			for _, h := range want[i] {
				scores[h.ID] = h.Score
			}
			for _, h := range got[i] {
				if s, ok := scores[h.ID]; ok {
					same++
					if s != h.Score {
						c.Fatalf("score %v, want %v", h.Score, s)
					}
				}
			}
		}
		c.Logf("%d of %d facts are the same", same, questions*10)
		if same < questions*10*99/100 {
			c.Fatalf("only %d of %d facts are the same", same, questions*10)
		}
	})
}

// A dump restored on another PostgreSQL server arrives with the random id, maybe
// the same database OID, and the collection name of the original in its state.
func TestACopyOnAnotherClusterKeepsTheCollectionOfTheOriginal(t *testing.T) {
	eachBackend(t, func(c *copyTest) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		instance, err := c.st.InstanceID(ctx)
		if err != nil {
			c.Fatal(err)
		}
		meta, err := c.st.IndexMeta(ctx)
		if err != nil {
			c.Fatal(err)
		}
		prefix := "onemem_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
		// The original has the same random id and OID, in another cluster.
		var id, oid string
		if err := c.db.QueryRow(`SELECT m.instance_id::text, d.oid::text FROM index_meta m, pg_database d
			WHERE m.id = 'default' AND d.datname = current_database()`).Scan(&id, &oid); err != nil {
			c.Fatal(err)
		}
		original := fmt.Sprintf("%s_%s_%s_1_v%d_%d", prefix, strings.ReplaceAll(id, "-", "_"), oid, meta.Version, meta.Dim)
		drop := func(name string) { c.Cleanup(func() { _ = c.idx.Drop(context.Background(), name) }) }
		drop(original)
		if err := c.idx.Create(ctx, original, meta.Dim); err != nil {
			c.Fatal(err)
		}
		owner, err := domain.VectorOwner(c.mine)
		if err != nil {
			c.Fatal(err)
		}
		if err := c.idx.Upsert(ctx, original, []domain.VectorPoint{{ID: uuid.NewString(), Owner: owner, Vector: axis(0)}}); err != nil {
			c.Fatal(err)
		}
		if err := c.st.SetVectorTarget(ctx, c.idx.Backend(), original); err != nil {
			c.Fatal(err)
		}

		variable := map[string]string{vectorindex.Qdrant: "ONEMEM_TEST_QDRANT_URL", vectorindex.Milvus: "ONEMEM_TEST_MILVUS_URL"}
		s := &server{store: c.st, Options: Options{Config: config.Config{Vectors: config.VectorBackend{
			Backend: c.idx.Backend(), URL: os.Getenv(variable[c.idx.Backend()]), Prefix: prefix, Timeout: 10 * time.Second,
		}}}}
		if err := s.startVectorIndex(ctx, instance); err != nil {
			c.Fatal(err)
		}
		eventually(c.T, "the copy builds its own collection", func() bool { return c.backendInUse() == c.idx.Backend() })

		target, err := c.st.VectorTarget(ctx)
		if err != nil {
			c.Fatal(err)
		}
		drop(target.Collection)
		if target.Collection == original {
			c.Fatalf("the copy uses the collection of the original: %s", original)
		}
		if has, err := c.idx.Exists(ctx, original); err != nil || !has {
			c.Fatalf("the collection of the original is gone: %v, %v", has, err)
		}
		if n, err := c.idx.Count(ctx, original); err != nil || n != 1 {
			c.Fatalf("the original holds %d vectors, %v", n, err)
		}
	})
}

// failingStore fails to name the new copy once, as a lost connection would.
type failingStore struct {
	*postgres.Store
	fail bool
}

func (s *failingStore) SetVectorTarget(ctx context.Context, backend, collection string) error {
	if s.fail && backend != "" {
		s.fail = false
		return errors.New("connection lost")
	}
	return s.Store.SetVectorTarget(ctx, backend, collection)
}

func TestAnInterruptedRebuildStartsOver(t *testing.T) {
	eachBackend(t, func(c *copyTest) {
		ctx := context.Background()
		a := c.add(c.mine, "a", axis(0))
		c.sync()
		if err := c.idx.Drop(ctx, c.collection); err != nil {
			c.Fatal(err)
		}
		st := &failingStore{c.st, true}
		c.worker = vectorsync.New(st, c.idx, c.collection, c.collection, testDim)
		if err := c.worker.Sync(ctx); err == nil {
			c.Fatal("the lost connection was hidden")
		}
		c.recall(c.mine, axis(0), a)
		c.sync()
		c.recall(c.mine, axis(0), a)
		c.verify(vectorsync.Difference{Stored: 1, Copied: 1})
	})
}

// A restore of either side leaves both with rows that the other does not know.
func TestARestartComparesTheCopy(t *testing.T) {
	eachBackend(t, func(c *copyTest) {
		ctx := context.Background()
		a := c.add(c.mine, "a", axis(0))
		b := c.add(c.mine, "b", axis(0))
		c.sync()
		if err := c.idx.Delete(ctx, c.collection, []string{a}); err != nil {
			c.Fatal(err)
		}
		c.worker = c.newWorker(c.collection)
		c.sync()
		c.recall(c.mine, axis(0), a, b)

		owner, err := domain.VectorOwner(c.mine)
		if err != nil {
			c.Fatal(err)
		}
		if err := c.idx.Upsert(ctx, c.collection, []domain.VectorPoint{{ID: uuid.NewString(), Owner: owner, Vector: axis(0)}}); err != nil {
			c.Fatal(err)
		}
		c.worker = c.newWorker(c.collection)
		c.sync()
		c.recall(c.mine, axis(0), a, b)
		c.verify(vectorsync.Difference{Stored: 2, Copied: 2})
	})
}

func TestAReplacedCollectionIsRemovedLater(t *testing.T) {
	eachBackend(t, func(c *copyTest) {
		ctx := context.Background()
		c.sync()
		// "vectors reindex", then a new index version before the next start.
		if err := c.st.SetVectorTarget(ctx, "", ""); err != nil {
			c.Fatal(err)
		}
		if target, err := c.st.VectorTarget(ctx); err != nil || !slices.Equal(target.Retired, []string{c.idx.Backend() + "/" + c.collection}) {
			c.Fatalf("target = %+v, %v", target, err)
		}
		next := c.collection + "b"
		c.Cleanup(func() { _ = c.idx.Drop(ctx, next) })
		c.worker = c.newWorker(next)
		c.sync()
		if has, err := c.idx.Exists(ctx, c.collection); err != nil || has {
			c.Fatalf("the old collection still exists: %v, %v", has, err)
		}
		if target, err := c.st.VectorTarget(ctx); err != nil || len(target.Retired) != 0 {
			c.Fatalf("target = %+v, %v", target, err)
		}
	})
}
