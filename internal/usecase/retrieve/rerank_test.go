package retrieve

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain/policy"
)

type stubReranker struct {
	model  string
	scores []float64
	err    error
	delay  time.Duration
	docs   []string
	calls  int
}

func (s *stubReranker) Model() string { return s.model }

func (s *stubReranker) Rerank(ctx context.Context, query string, docs []string) ([]float64, error) {
	s.calls++
	s.docs = docs
	if s.delay > 0 {
		select {
		case <-time.After(s.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if s.err != nil {
		return nil, s.err
	}
	return s.scores, nil
}

func fusedCandidates(n int) []Candidate {
	out := make([]Candidate, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, Candidate{
			ID:      "c" + string(rune('1'+i)),
			Kind:    "fact",
			Content: "doc " + string(rune('a'+i)),
			Fused:   1 / float64(i+1),
		})
	}
	return out
}

func ids(cands []Candidate) []string {
	out := make([]string, 0, len(cands))
	for _, c := range cands {
		out = append(out, c.ID)
	}
	return out
}

func rerankPolicy() policy.RerankPolicy {
	return policy.RerankPolicy{Enabled: true, TopIn: 20, TopOut: 8, TimeoutMS: 150}
}

func TestRerankReordersByCrossEncoderScore(t *testing.T) {
	stub := &stubReranker{scores: []float64{0.1, 0.9, 0.2, 0.8, 0.3}}
	r := &Retriever{Reranker: stub}
	got, code := r.rerank(context.Background(), "q", fusedCandidates(5), rerankPolicy(), 0.7, 8, "")
	if code != "" {
		t.Fatalf("degraded = %q, want empty", code)
	}
	want := []string{"c2", "c4", "c5", "c3", "c1"}
	if strings.Join(ids(got), ",") != strings.Join(want, ",") {
		t.Fatalf("order = %v, want %v", ids(got), want)
	}
	if stub.calls != 1 {
		t.Fatalf("reranker calls = %d, want 1", stub.calls)
	}
}

func TestRerankScoresNeverLeakIntoResults(t *testing.T) {
	stub := &stubReranker{scores: []float64{0.1, 0.9, 0.2}}
	r := &Retriever{Reranker: stub}
	fused := fusedCandidates(3)
	before := map[string]float64{}
	for _, c := range fused {
		before[c.ID] = c.Fused
	}
	got, _ := r.rerank(context.Background(), "q", fused, rerankPolicy(), 0.7, 8, "")
	for _, c := range got {
		if c.Score != 0 || c.Fused != before[c.ID] {
			t.Fatalf("candidate %s score=%v fused=%v, want fused=%v", c.ID, c.Score, c.Fused, before[c.ID])
		}
	}
}

func TestRerankErrorKeepsRRFOrder(t *testing.T) {
	stub := &stubReranker{err: errors.New("boom")}
	r := &Retriever{Reranker: stub}
	fused := fusedCandidates(5)
	got, code := r.rerank(context.Background(), "q", fused, rerankPolicy(), 0.7, 8, "")
	if code != DegradedRerankDisabled {
		t.Fatalf("degraded = %q, want %q", code, DegradedRerankDisabled)
	}
	want := MMR(fused, 8, 0.7)
	if strings.Join(ids(got), ",") != strings.Join(ids(want), ",") {
		t.Fatalf("fallback order = %v, want RRF order %v", ids(got), ids(want))
	}
}

func TestRerankTimeoutKeepsRRFOrder(t *testing.T) {
	stub := &stubReranker{delay: 2 * time.Second, scores: []float64{0.1}}
	r := &Retriever{Reranker: stub}
	rp := rerankPolicy()
	rp.TimeoutMS = 20
	start := time.Now()
	got, code := r.rerank(context.Background(), "q", fusedCandidates(3), rp, 0.7, 8, "")
	if code != DegradedRerankDisabled {
		t.Fatalf("degraded = %q, want %q", code, DegradedRerankDisabled)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("rerank blocked for %v, want deadline near 20ms", elapsed)
	}
	if len(got) == 0 {
		t.Fatal("fallback returned no candidates")
	}
}

func TestRerankWithoutClientDegrades(t *testing.T) {
	r := &Retriever{}
	fused := fusedCandidates(3)
	got, code := r.rerank(context.Background(), "q", fused, rerankPolicy(), 0.7, 8, "")
	if code != DegradedRerankDisabled {
		t.Fatalf("degraded = %q, want %q", code, DegradedRerankDisabled)
	}
	if strings.Join(ids(got), ",") != strings.Join(ids(MMR(fused, 8, 0.7)), ",") {
		t.Fatalf("order = %v, want RRF order", ids(got))
	}
}

func TestRerankUsesTopInAndTopOut(t *testing.T) {
	stub := &stubReranker{scores: []float64{0.1, 0.2, 0.3}}
	r := &Retriever{Reranker: stub}
	rp := rerankPolicy()
	rp.TopIn = 3
	rp.TopOut = 2
	got, _ := r.rerank(context.Background(), "q", fusedCandidates(6), rp, 0.7, 6, "")
	if len(stub.docs) != 3 {
		t.Fatalf("documents sent = %d, want 3", len(stub.docs))
	}
	if len(got) != 2 {
		t.Fatalf("returned %d candidates, want 2", len(got))
	}
	if got[0].ID != "c3" {
		t.Fatalf("first = %s, want c3", got[0].ID)
	}
}

func TestRerankRejectsScoreCountMismatch(t *testing.T) {
	stub := &stubReranker{scores: []float64{0.9}}
	r := &Retriever{Reranker: stub}
	_, code := r.rerank(context.Background(), "q", fusedCandidates(3), rerankPolicy(), 0.7, 8, "")
	if code != DegradedRerankDisabled {
		t.Fatalf("degraded = %q, want %q", code, DegradedRerankDisabled)
	}
}
