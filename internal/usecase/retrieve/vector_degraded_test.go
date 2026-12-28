package retrieve

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/policy"
)

type vectorFails struct {
	lexicalStore
	err error
}

func (s *vectorFails) RecallFactsVector(context.Context, domain.Scope, domain.Query, []float32) ([]domain.FactHit, error) {
	return nil, s.err
}

// An external index that is down costs its own candidates and nothing else. An
// error of the database still fails the recall.
func TestRecallAnswersWithoutTheVectorIndex(t *testing.T) {
	st := &vectorFails{lexicalStore{dim: 4}, fmt.Errorf("%w: qdrant: search: refused", domain.ErrVectorIndex)}
	r := &Retriever{Store: st, Embedder: embedClient(t, slowEmbedServer(t, 0).URL, time.Second)}
	res, _ := recallOnce(t, r)
	if len(res.Items) != 1 || !res.Transient || !slices.Contains(res.Degraded, DegradedVector) {
		t.Fatalf("items = %d, transient = %v, degraded = %v", len(res.Items), res.Transient, res.Degraded)
	}
	st.err = errors.New("connection lost")
	q := Query{Text: "postgres", Facts: true}
	if _, err := r.Recall(context.Background(), domain.Scope{TenantID: "t", UserID: "u"}, q, policy.Default()); err == nil {
		t.Fatal("a database error was hidden")
	}
}
