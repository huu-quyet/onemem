package recall_test

import (
	"context"
	"errors"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/usecase/recall"
	"github.com/huu-quyet/onemem/internal/usecase/retrieve"
)

// faultyStore can fail or block single reads.
type faultyStore struct {
	*fakeStore
	profile  string
	events   []domain.EventHit
	graphErr error
	epochErr error
	entered  chan struct{}
	release  chan struct{}
}

func (f *faultyStore) CacheVersions(ctx context.Context, s domain.Scope) (domain.CacheVersions, error) {
	if f.epochErr != nil {
		return domain.CacheVersions{}, f.epochErr
	}
	return f.fakeStore.CacheVersions(ctx, s)
}

func (f *faultyStore) ActiveProfile(context.Context, domain.Scope) (domain.Profile, bool, error) {
	return domain.Profile{ID: "p1", Rendered: f.profile, TokenCount: 3}, f.profile != "", nil
}

func (f *faultyStore) RecallEvents(context.Context, domain.Scope, domain.Query) ([]domain.EventHit, error) {
	return f.events, nil
}

func (f *faultyStore) RecallFactsGraph(context.Context, domain.Scope, domain.Query) ([]domain.FactHit, error) {
	return nil, f.graphErr
}

func (f *faultyStore) RecallFactsVector(context.Context, domain.Scope, domain.Query, []float32) ([]domain.FactHit, error) {
	return []domain.FactHit{{ID: "vec", Kind: "fact", Statement: "found by meaning", Confidence: 1, ValidFrom: time.Now()}}, nil
}

func (f *faultyStore) RecallDecisionsVector(context.Context, domain.Scope, domain.Query, []float32) ([]domain.DecisionHit, error) {
	return nil, nil
}

func (f *faultyStore) RecallFacts(ctx context.Context, s domain.Scope, q domain.Query) ([]domain.FactHit, error) {
	if f.release != nil {
		select {
		case f.entered <- struct{}{}:
		default:
		}
		select {
		case <-f.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return f.fakeStore.RecallFacts(ctx, s, q)
}

func faulty(cache bool) (*faultyStore, *recall.Service) {
	st := &faultyStore{fakeStore: &fakeStore{cold: 1, hot: 1}}
	svc := cached(st.fakeStore)
	svc.Store, svc.Retriever = st, retrieve.Retriever{Store: st}
	if !cache {
		svc.Caches = recall.Caches{}
	}
	return st, svc
}

func ask(t *testing.T, svc *recall.Service, req recall.Request) recall.Result {
	t.Helper()
	req.Query = "tea"
	res, err := svc.Recall(context.Background(), alice, req, resolved())
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestARequestWithoutProfileDoesNotLendItsRender(t *testing.T) {
	st, svc := faulty(true)
	st.profile = "PROFILE-TEXT"
	for _, tc := range []struct {
		kinds []string
		want  bool
	}{{[]string{"fact"}, false}, {nil, true}, {[]string{"fact"}, false}} {
		got := ask(t, svc, recall.Request{Kinds: tc.kinds, WithContext: true}).Context.Rendered
		if strings.Contains(got, "PROFILE-TEXT") != tc.want {
			t.Fatalf("kinds %v: profile rendered = %v", tc.kinds, !tc.want)
		}
	}
}

func TestFactOfKindEventIsRendered(t *testing.T) {
	st, svc := faulty(true)
	st.facts = []domain.FactHit{{ID: "f1", Kind: "event", Statement: "RELEASE HAPPENED", Confidence: 1, ValidFrom: time.Now()}}
	if text := ask(t, svc, recall.Request{WithContext: true}).Context.Rendered; !strings.Contains(text, "RELEASE HAPPENED") {
		t.Fatalf("context = %s", text)
	}
}

// The history of the current session already carries its turns; a turn of
// another session may be the only copy of what was said.
func TestContextHoldsTurnsOfOtherSessionsOnly(t *testing.T) {
	st, svc := faulty(true)
	st.events = []domain.EventHit{
		{ID: "e1", SessionID: alice.SessionID, Content: "SAID JUST NOW"},
		{ID: "e2", SessionID: "earlier", Content: "SAID LAST MONTH", Ts: time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)},
		{ID: "e3", SessionID: "earlier", Content: "PASTED LOG " + strings.Repeat("é", 5000)},
	}
	got := ask(t, svc, recall.Request{WithContext: true})
	if len(got.Items) != 3 {
		t.Fatalf("items = %+v", got.Items)
	}
	text := got.Context.Rendered
	if strings.Contains(text, "SAID JUST NOW") || !strings.Contains(text, "SAID LAST MONTH") || !strings.Contains(text, `date="2024-03-01"`) {
		t.Fatalf("context = %s", text)
	}
	if n := strings.Count(text, "é"); n == 0 || n > 1200 {
		t.Fatalf("the pasted turn kept %d of its characters", n)
	}
}

// A cached page of one session must not reach another, whose history holds other
// turns.
func TestTurnsOfTheAskingSessionRankLast(t *testing.T) {
	st, svc := faulty(true)
	st.events = []domain.EventHit{{ID: "a", SessionID: "s-a", Content: "green tea"}, {ID: "b", SessionID: "s-b", Content: "black coffee"}}
	for _, tc := range []struct{ session, first, cache string }{
		{"s-a", "b", recall.CacheMiss}, {"s-b", "a", recall.CacheMiss}, {"s-c", "a", recall.CacheHit}, {"s-a", "b", recall.CacheHit},
	} {
		who := alice
		who.SessionID = tc.session
		got, err := svc.Recall(context.Background(), who, recall.Request{Query: "tea"}, resolved())
		if err != nil || len(got.Items) != 2 {
			t.Fatalf("items = %+v, %v", got.Items, err)
		}
		if got.Items[0].ID != tc.first || got.Retrieval != tc.cache {
			t.Fatalf("session %s: first %s, cache %s; want %s, %s", tc.session, got.Items[0].ID, got.Retrieval, tc.first, tc.cache)
		}
	}
}

func TestAWindowNamedInTheQueryIsCachedForOneDay(t *testing.T) {
	_, svc := faulty(true)
	clock := time.Date(2026, 3, 1, 16, 0, 0, 0, time.UTC)
	svc.Now = func() time.Time { return clock }
	status := func() string {
		got, err := svc.Recall(context.Background(), alice, recall.Request{Query: "tea yesterday"}, resolved())
		if err != nil {
			t.Fatal(err)
		}
		return got.Retrieval
	}
	first, again := status(), status()
	svc.Location = time.FixedZone("UTC+9", 9*3600) // already the 2nd there
	elsewhere := status()
	svc.Location = nil
	clock = clock.Add(24 * time.Hour)
	if next := status(); first != recall.CacheMiss || again != recall.CacheHit || elsewhere != recall.CacheMiss || next != recall.CacheMiss {
		t.Fatalf("first %s, again %s, another zone %s, next day %s", first, again, elsewhere, next)
	}
}

type flakyEmbedder struct{ down bool }

func (e *flakyEmbedder) Model() string { return "m" }
func (e *flakyEmbedder) Dim() int      { return 2 }
func (e *flakyEmbedder) Embed(context.Context, llm.Kind, []string) ([][]float32, error) {
	if e.down {
		return nil, errors.New("provider down")
	}
	return [][]float32{{1, 0}}, nil
}

func TestAnOutageIsNotCached(t *testing.T) {
	_, svc := faulty(true)
	emb := &flakyEmbedder{down: true}
	svc.Retriever.Embedder = emb
	if got := ask(t, svc, recall.Request{}); len(got.Items) != 0 || !slices.Contains(got.Degraded, llm.CodeUnavailable) {
		t.Fatalf("during the outage: %+v", got)
	}
	emb.down = false
	if got := ask(t, svc, recall.Request{}); len(got.Items) != 1 || len(got.Degraded) != 0 {
		t.Fatalf("after the outage: %+v", got)
	}
	if got := ask(t, svc, recall.Request{}); got.Retrieval != recall.CacheHit {
		t.Fatalf("a healthy result was not cached: %s", got.Retrieval)
	}
}

type flakyChatter struct{ down bool }

func (c *flakyChatter) Model() string { return "m" }
func (c *flakyChatter) Chat(context.Context, llm.ChatRequest) (llm.ChatResponse, error) {
	if c.down {
		return llm.ChatResponse{}, errors.New("provider down")
	}
	return llm.ChatResponse{Text: "green tea"}, nil
}

type countingModel struct {
	flakyEmbedder
	flakyChatter
	embeds, chats int
}

func (c *countingModel) Model() string { return "m" }
func (c *countingModel) Embed(ctx context.Context, k llm.Kind, texts []string) ([][]float32, error) {
	c.embeds++
	return c.flakyEmbedder.Embed(ctx, k, texts)
}
func (c *countingModel) Chat(ctx context.Context, r llm.ChatRequest) (llm.ChatResponse, error) {
	c.chats++
	return c.flakyChatter.Chat(ctx, r)
}

// Ranking again for the asking session must not pay the models again.
func TestRankingTwiceCallsEachModelOnce(t *testing.T) {
	st, svc := faulty(true)
	st.events = []domain.EventHit{{ID: "a", SessionID: alice.SessionID, Content: "green tea"}}
	model := &countingModel{}
	svc.Retriever.Embedder, svc.Rewriter = model, retrieve.NewRewriter(model)
	pol := resolved()
	limit := int64(10000)
	pol.Policy.Retrieval.Rewrite = &policy.RewritePolicy{Enabled: true, BudgetTokensPerDay: &limit}
	if _, err := svc.Recall(context.Background(), alice, recall.Request{Query: "tea"}, pol); err != nil {
		t.Fatal(err)
	}
	if model.embeds != 1 || model.chats != 1 {
		t.Fatalf("%d embeddings and %d rewrites", model.embeds, model.chats)
	}
}

func TestAFailedRewriteIsNotCached(t *testing.T) {
	_, svc := faulty(true)
	chat := &flakyChatter{down: true}
	svc.Rewriter = retrieve.NewRewriter(chat)
	pol := resolved()
	limit := int64(10000)
	pol.Policy.Retrieval.Rewrite = &policy.RewritePolicy{Enabled: true, BudgetTokensPerDay: &limit}
	for _, tc := range []struct {
		down, degraded bool
		cache          string
	}{{true, true, recall.CacheMiss}, {false, false, recall.CacheMiss}, {false, false, recall.CacheHit}} {
		chat.down = tc.down
		got, err := svc.Recall(context.Background(), alice, recall.Request{Query: "tea"}, pol)
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(got.Degraded, retrieve.DegradedRewrite) != tc.degraded || got.Retrieval != tc.cache {
			t.Fatalf("model down %v: degraded %v, cache %s", tc.down, got.Degraded, got.Retrieval)
		}
	}
}

// A turn changes no fact, so it moves no epoch; the next question must still
// see it when raw turns are searched.
func TestANewTurnIsSeenByTheNextRecall(t *testing.T) {
	st, svc := faulty(true)
	facts := recall.Request{Kinds: []string{"fact"}}
	sure := recall.Request{Kinds: []string{"fact"}, MinConfidence: 0.5}
	ask(t, svc, facts)
	ask(t, svc, sure)
	st.journal++
	st.events = []domain.EventHit{{ID: "e1", Content: "the tea is in the left cupboard"}}
	if got := ask(t, svc, facts); len(got.Items) != 1 {
		t.Fatalf("the new turn is missing: %+v", got)
	}
	if got := ask(t, svc, sure); got.Retrieval != recall.CacheHit {
		t.Fatalf("a recall without raw turns lost its entry: %s", got.Retrieval)
	}
}

func TestPrewarmServesASessionUnderItsHostName(t *testing.T) {
	_, svc := faulty(true)
	warm, later := alice, alice
	warm.SessionID, later.SessionID = "018f0000-0000-7000-8000-000000000001", "chat-1"
	if _, err := svc.Recall(context.Background(), warm, recall.Request{Query: "tea"}, resolved()); err != nil {
		t.Fatal(err)
	}
	got, err := svc.Recall(context.Background(), later, recall.Request{Query: "tea"}, resolved())
	if err != nil || got.Retrieval != recall.CacheHit {
		t.Fatalf("cache %s, %v", got.Retrieval, err)
	}
}

func TestNoEmbeddingModelIsCached(t *testing.T) {
	_, svc := faulty(true)
	ask(t, svc, recall.Request{})
	if got := ask(t, svc, recall.Request{}); got.Retrieval != recall.CacheHit || !slices.Contains(got.Degraded, llm.CodeNoEmbedding) {
		t.Fatalf("got %+v", got)
	}
}

func TestAGraphFailureIsReported(t *testing.T) {
	st, svc := faulty(true)
	st.graphErr = errors.New("down")
	if got := ask(t, svc, recall.Request{}); !slices.Contains(got.Degraded, retrieve.DegradedGraph) {
		t.Fatalf("degraded = %v", got.Degraded)
	}
	st.graphErr = nil
	if got := ask(t, svc, recall.Request{}); slices.Contains(got.Degraded, retrieve.DegradedGraph) {
		t.Fatal("the failure was cached")
	}
}

func TestUnknownEpochUsesNoCache(t *testing.T) {
	st, svc := faulty(true)
	st.epochErr = errors.New("down")
	st.facts = []domain.FactHit{{ID: "f1", Kind: "fact", Statement: "tea", Confidence: 1, ValidFrom: time.Now()}}
	ask(t, svc, recall.Request{})
	st.facts = nil
	if got := ask(t, svc, recall.Request{}); len(got.Items) != 0 {
		t.Fatalf("a forgotten fact was served: %+v", got.Items)
	}
}

func TestACancelledLeaderDoesNotFailTheOthers(t *testing.T) {
	for _, cache := range []bool{false, true} {
		st, svc := faulty(cache)
		st.entered, st.release = make(chan struct{}, 1), make(chan struct{})
		lead, cancel := context.WithCancel(context.Background())
		run := func(ctx context.Context) chan error {
			done := make(chan error, 1)
			go func() { _, err := svc.Recall(ctx, alice, recall.Request{Query: "tea"}, resolved()); done <- err }()
			return done
		}
		first := run(lead)
		<-st.entered
		second := run(context.Background())
		time.Sleep(50 * time.Millisecond)
		cancel()
		if err := <-first; !errors.Is(err, context.Canceled) {
			t.Fatalf("cache=%v: the cancelled request returned %v", cache, err)
		}
		close(st.release)
		if err := <-second; err != nil {
			t.Fatalf("cache=%v: the waiting request failed: %v", cache, err)
		}
		if st.factReads != 1 {
			t.Fatalf("cache=%v: %d computations", cache, st.factReads)
		}
	}
}
