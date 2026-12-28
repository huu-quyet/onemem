package recall_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/usecase/recall"
	"github.com/huu-quyet/onemem/internal/usecase/retrieve"
)

// echoStore answers every fact search with the words it was asked for, and
// remembers two earlier questions.
type echoStore struct{ *fakeStore }

func (echoStore) RecallFacts(_ context.Context, _ domain.Scope, q domain.Query) ([]domain.FactHit, error) {
	return []domain.FactHit{{ID: q.Text, Kind: "fact", Statement: q.Text, Confidence: 1, ValidFrom: time.Now()}}, nil
}

func (echoStore) RecentQueries(context.Context, domain.Scope, string, int) ([]domain.QuerySample, error) {
	return []domain.QuerySample{{Text: "tea"}, {Text: "coffee"}}, nil
}

// answeringChatter rewrites a query with a function of it.
type answeringChatter func(string) string

func (answeringChatter) Model() string { return "m" }
func (c answeringChatter) Chat(_ context.Context, r llm.ChatRequest) (llm.ChatResponse, error) {
	return llm.ChatResponse{Text: c(r.Messages[len(r.Messages)-1].Content)}, nil
}

func rewriting() policy.Resolved {
	pol := resolved()
	limit := int64(10000)
	pol.Policy.Retrieval.Rewrite = &policy.RewritePolicy{Enabled: true, BudgetTokensPerDay: &limit}
	return pol
}

func TestEveryPrewarmedQueryGetsItsOwnRewrite(t *testing.T) {
	st := echoStore{&fakeStore{cold: 1, hot: 1}}
	svc := cached(st.fakeStore)
	svc.Store, svc.Retriever = st, retrieve.Retriever{Store: st}
	svc.Rewriter = retrieve.NewRewriter(answeringChatter(func(q string) string { return "strong " + q }))
	pol := rewriting()

	svc.Prewarm(context.Background(), alice, pol)
	for _, query := range []string{"tea", "coffee"} {
		got, err := svc.Recall(context.Background(), alice, recall.Request{Query: query}, pol)
		if err != nil {
			t.Fatal(err)
		}
		if got.Retrieval != recall.CacheHit || len(got.Items) != 1 || got.Items[0].Content != "strong "+query {
			t.Fatalf("%s: cache %s, items %+v", query, got.Retrieval, got.Items)
		}
	}
}

// keenReranker likes green best and counts how often it is asked.
type keenReranker struct{ calls int }

func (r *keenReranker) Model() string { return "m" }
func (r *keenReranker) Rerank(_ context.Context, _ string, docs []string) ([]float64, error) {
	r.calls++
	out := make([]float64, len(docs))
	for i, d := range docs {
		out[i] = 0.1
		if strings.Contains(d, "green") {
			out[i] = 0.9
		}
	}
	return out, nil
}

func TestRerankedTurnsOfTheAskingSessionRankLastForOneModelCall(t *testing.T) {
	pol := resolved()
	pol.Policy.Retrieval.Rerank = &policy.RerankPolicy{Enabled: true, TopIn: 20, TopOut: 8, TimeoutMS: 150}
	for name, warmed := range map[string]bool{"computed by this request": false, "shared answer cached by another session": true} {
		t.Run(name, func(t *testing.T) {
			st, svc := faulty(true)
			st.events = []domain.EventHit{{ID: "a", SessionID: "s-a", Content: "green tea"}, {ID: "b", SessionID: "s-b", Content: "black coffee"}}
			model := &keenReranker{}
			svc.Retriever.Reranker = model
			ask := func(session string) []string {
				t.Helper()
				who := alice
				who.SessionID = session
				got, err := svc.Recall(context.Background(), who, recall.Request{Query: "tea"}, pol)
				if err != nil {
					t.Fatal(err)
				}
				var order []string
				for _, it := range got.Items {
					order = append(order, it.ID)
				}
				return order
			}
			if warmed {
				if got := ask("s-c"); !slices.Equal(got, []string{"a", "b"}) {
					t.Fatalf("order for another session = %v", got)
				}
				model.calls, st.factReads = 0, 0
			}
			if got := ask("s-a"); !slices.Equal(got, []string{"b", "a"}) {
				t.Fatalf("order = %v", got)
			}
			if model.calls != 1 || st.factReads != 1 {
				t.Fatalf("%d rerank calls and %d searches", model.calls, st.factReads)
			}
		})
	}
}

func TestATurnOfTheAskingSessionDoesNotTakeThePlaceOfAnotherMemory(t *testing.T) {
	st, svc := faulty(true)
	st.facts = []domain.FactHit{{ID: "f1", Kind: "fact", Statement: "tea is in the cupboard", Confidence: 1, ValidFrom: time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)}}
	st.events = []domain.EventHit{{ID: "a", SessionID: alice.SessionID, Content: "green tea", Ts: time.Now()}}
	got := ask(t, svc, recall.Request{TopK: 1})
	if len(got.Items) != 1 || got.Items[0].ID != "f1" {
		t.Fatalf("items = %+v", got.Items)
	}
}

// The reranker sees a few candidates only. When the caller's own turns are among
// them, what it did not see still comes first.
func TestOwnTurnsDoNotFillThePageOfASmallRerank(t *testing.T) {
	pol := resolved()
	pol.Policy.Retrieval.Rerank = &policy.RerankPolicy{Enabled: true, TopIn: 1, TopOut: 1, TimeoutMS: 150}
	st, svc := faulty(true)
	st.facts = []domain.FactHit{{ID: "f1", Kind: "fact", Statement: "tea is in the cupboard", Confidence: 1, ValidFrom: time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)}}
	st.events = []domain.EventHit{{ID: "a", SessionID: alice.SessionID, Content: "green tea", Ts: time.Now()}}
	model := &keenReranker{}
	svc.Retriever.Reranker = model
	got, err := svc.Recall(context.Background(), alice, recall.Request{Query: "tea", TopK: 1}, pol)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Items) != 1 || got.Items[0].ID != "f1" || model.calls != 1 {
		t.Fatalf("%d rerank calls, items %+v", model.calls, got.Items)
	}
}

// The rewrite can add a time that the question did not name, and that time means
// another day tomorrow.
func TestARewrittenQueryIsCachedForOneDay(t *testing.T) {
	_, svc := faulty(true)
	clock := time.Date(2026, 3, 1, 16, 0, 0, 0, time.UTC)
	svc.Now = func() time.Time { return clock }
	svc.Rewriter = retrieve.NewRewriter(answeringChatter(func(q string) string { return q + " yesterday" }))
	pol := rewriting()
	status := func() string {
		got, err := svc.Recall(context.Background(), alice, recall.Request{Query: "tea"}, pol)
		if err != nil {
			t.Fatal(err)
		}
		return got.Retrieval
	}
	first, again := status(), status()
	clock = clock.Add(24 * time.Hour)
	if next := status(); first != recall.CacheMiss || again != recall.CacheHit || next != recall.CacheMiss {
		t.Fatalf("first %s, again %s, next day %s", first, again, next)
	}
}

func TestOneTagWithACommaIsNotTwoTags(t *testing.T) {
	_, svc := faulty(true)
	ask(t, svc, recall.Request{Tags: []string{"a,b"}})
	if got := ask(t, svc, recall.Request{Tags: []string{"a", "b"}}); got.Retrieval != recall.CacheMiss {
		t.Fatalf("cache %s", got.Retrieval)
	}
}
