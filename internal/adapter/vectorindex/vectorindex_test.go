package vectorindex

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/domain"
)

// servers are the products to test against. Each needs an address in the
// environment, because the tests write to it.
var servers = map[string]string{Qdrant: "ONEMEM_TEST_QDRANT_URL", Milvus: "ONEMEM_TEST_MILVUS_URL"}

func eachServer(t *testing.T, test func(t *testing.T, idx domain.VectorIndex, collection string)) {
	for backend, variable := range servers {
		t.Run(backend, func(t *testing.T) {
			url := os.Getenv(variable)
			if url == "" {
				t.Skip(variable + " is not set")
			}
			idx, err := New(Options{Backend: backend, URL: url, SearchTimeout: 10 * time.Second})
			if err != nil {
				t.Fatal(err)
			}
			collection := "onemem_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
			t.Cleanup(func() {
				if err := idx.Drop(context.Background(), collection); err != nil {
					t.Error(err)
				}
			})
			test(t, idx, collection)
		})
	}
}

func newOwner(t *testing.T) string {
	t.Helper()
	owner, err := domain.VectorOwner(domain.Scope{TenantID: uuid.NewString(), UserID: uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	return owner
}

func TestAnIndexKeepsOwnersApart(t *testing.T) {
	eachServer(t, func(t *testing.T, idx domain.VectorIndex, collection string) {
		ctx := context.Background()
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		has, err := idx.Exists(ctx, collection)
		must(err)
		if has {
			t.Fatal("a collection exists before it was made")
		}
		must(idx.Create(ctx, collection, 3))
		if has, err = idx.Exists(ctx, collection); err != nil || !has {
			t.Fatalf("exists = %v, %v", has, err)
		}

		mine, theirs := newOwner(t), newOwner(t)
		near, far, foreign := uuid.NewString(), uuid.NewString(), uuid.NewString()
		must(idx.Upsert(ctx, collection, []domain.VectorPoint{
			{ID: far, Owner: mine, Vector: []float32{0, 1, 0}},
			{ID: near, Owner: mine, Vector: []float32{1, .1, 0}},
			{ID: foreign, Owner: theirs, Vector: []float32{1, 0, 0}},
		}))
		search := func(owner string, limit int, want ...string) {
			t.Helper()
			got, err := idx.Search(ctx, collection, owner, []float32{1, 0, 0}, limit)
			must(err)
			if !slices.Equal(got, want) {
				t.Fatalf("search = %v, want %v", got, want)
			}
		}
		search(mine, 1000, near, far)
		search(mine, 1, near)
		search(theirs, 10, foreign)
		search(newOwner(t), 10)

		// The same id again replaces the point.
		must(idx.Upsert(ctx, collection, []domain.VectorPoint{{ID: far, Owner: mine, Vector: []float32{1, 0, 0}}}))
		search(mine, 10, far, near)

		missing := uuid.NewString()
		must(idx.Delete(ctx, collection, []string{near, missing}))
		search(mine, 10, far)
		present, err := idx.Present(ctx, collection, []string{near, far, missing, foreign})
		must(err)
		slices.Sort(present)
		want := []string{far, foreign}
		slices.Sort(want)
		if !slices.Equal(present, want) {
			t.Fatalf("present = %v, want %v", present, want)
		}
		if n, err := idx.Count(ctx, collection); err != nil || n != 2 {
			t.Fatalf("count = %d, %v", n, err)
		}

		if err := idx.Upsert(ctx, collection, []domain.VectorPoint{{ID: near, Owner: mine, Vector: []float32{1}}}); !errors.Is(err, domain.ErrVectorIndex) {
			t.Fatalf("a vector of another width: %v", err)
		}
		// Making it again starts from nothing, whatever it held.
		must(idx.Create(ctx, collection, 2))
		if n, err := idx.Count(ctx, collection); err != nil || n != 0 {
			t.Fatalf("count after making it again = %d, %v", n, err)
		}
		must(idx.Drop(ctx, collection))
		must(idx.Drop(ctx, collection))
		if _, err := idx.Search(ctx, collection, mine, []float32{1, 0}, 1); !errors.Is(err, domain.ErrVectorIndex) {
			t.Fatalf("search without a collection: %v", err)
		}
	})
}

// A batch of wide vectors goes out in requests that the server accepts.
func TestAnIndexTakesAFullBatch(t *testing.T) {
	eachServer(t, func(t *testing.T, idx domain.VectorIndex, collection string) {
		ctx := context.Background()
		const dim, n = 1024, 300
		if err := idx.Create(ctx, collection, dim); err != nil {
			t.Fatal(err)
		}
		owner := newOwner(t)
		points := make([]domain.VectorPoint, n)
		for i := range points {
			vec := make([]float32, dim)
			for j := range vec {
				vec[j] = 1 / float32(i*j+3)
			}
			points[i] = domain.VectorPoint{ID: uuid.NewString(), Owner: owner, Vector: vec}
		}
		if err := idx.Upsert(ctx, collection, points); err != nil {
			t.Fatal(err)
		}
		if got, err := idx.Count(ctx, collection); err != nil || got != n {
			t.Fatalf("count = %d, %v", got, err)
		}
		if ids, err := idx.Search(ctx, collection, owner, points[7].Vector, n); err != nil || len(ids) < n*95/100 || ids[0] != points[7].ID {
			t.Fatalf("search found %d of %d, %v", len(ids), n, err)
		}
	})
}

func TestFailuresAreMarkedAndHideTheKey(t *testing.T) {
	const key = "very-secret"
	answers := map[string]http.HandlerFunc{
		"refused":  func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) },
		"not json": func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>")) },
		"code":     func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"code":100,"message":"no"}`)) },
		"redirects": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://127.0.0.1:1/", http.StatusFound)
		},
		// The server notices that the client left only after it read the request.
		"too slow": func(_ http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
		},
	}
	for name, answer := range answers {
		srv := httptest.NewServer(answer)
		for backend := range servers {
			idx, err := New(Options{Backend: backend, URL: srv.URL, APIKey: key, SearchTimeout: 200 * time.Millisecond})
			if err != nil {
				t.Fatal(err)
			}
			_, err = idx.Search(context.Background(), "c", newOwner(t), []float32{1}, 1)
			if backend == Qdrant && name == "code" {
				continue // not an answer Qdrant gives
			}
			if !errors.Is(err, domain.ErrVectorIndex) || strings.Contains(err.Error(), key) {
				t.Errorf("%s, %s: %v", backend, name, err)
			}
		}
		srv.CloseClientConnections()
		srv.Close()
	}
}

func TestMilvusFiltersHoldOnlyIDs(t *testing.T) {
	idx, err := New(Options{Backend: Milvus, URL: "http://127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	const injected = `x"] or id != ""`
	if err := idx.Delete(ctx, "c", []string{injected}); err == nil || !strings.Contains(err.Error(), "not a fact id") {
		t.Errorf("delete: %v", err)
	}
	if _, err := idx.Search(ctx, "c", injected, nil, 1); err == nil || !strings.Contains(err.Error(), "not an owner") {
		t.Errorf("search: %v", err)
	}
}
