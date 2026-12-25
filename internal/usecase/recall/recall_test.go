package recall_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/cache"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/usecase/recall"
	"github.com/huu-quyet/onemem/internal/usecase/retrieve"
)

var alice = domain.Scope{TenantID: "acme", UserID: "alice", AgentID: "planner", SessionID: "s1"}

// fakeStore answers from memory. A method a test does not expect panics on the
// nil embedded interface.
type fakeStore struct {
	recall.Store
	cold, hot int64
	journal   int64
	facts     []domain.FactHit
	factReads int
	// lessonReads counts reads of the lesson source.
	lessonReads int
	failure     error
	decisions   []domain.DecisionHit
	// decisionQuery is the last register query; nil when the register was not read.
	decisionQuery *domain.Query
	skillsByAsk   map[string]domain.Skill
	habits        []domain.Habit
	habitQuery    *domain.HabitQuery
}

func (f *fakeStore) Habits(_ context.Context, _ domain.Scope, q domain.HabitQuery) ([]domain.Habit, error) {
	f.habitQuery = &q
	return f.habits, nil
}

func (f *fakeStore) CacheVersions(context.Context, domain.Scope) (domain.CacheVersions, error) {
	return domain.CacheVersions{Cold: f.cold, Hot: f.hot, Journal: f.journal}, nil
}
func (f *fakeStore) IndexMeta(context.Context) (domain.IndexMeta, error) {
	return domain.IndexMeta{Version: 1}, nil
}
func (f *fakeStore) ActiveProfile(context.Context, domain.Scope) (domain.Profile, bool, error) {
	return domain.Profile{}, false, nil
}
func (f *fakeStore) RecallFacts(context.Context, domain.Scope, domain.Query) ([]domain.FactHit, error) {
	f.factReads++
	return f.facts, f.failure
}
func (f *fakeStore) RecallFactsGraph(context.Context, domain.Scope, domain.Query) ([]domain.FactHit, error) {
	return nil, nil
}
func (f *fakeStore) RecallEvents(context.Context, domain.Scope, domain.Query) ([]domain.EventHit, error) {
	return nil, nil
}
func (f *fakeStore) RecallLessons(context.Context, domain.Scope, domain.Query) ([]domain.LessonHit, error) {
	f.lessonReads++
	return nil, nil
}
func (f *fakeStore) RecallDecisions(_ context.Context, _ domain.Scope, q domain.Query) ([]domain.DecisionHit, error) {
	f.decisionQuery = &q
	return f.decisions, nil
}
func (f *fakeStore) SearchProcedures(context.Context, domain.Scope, domain.RegistryQuery, string, []float32) ([]domain.ProcedureHit, error) {
	return nil, nil
}
func (f *fakeStore) SearchSkills(_ context.Context, _ domain.Scope, _ domain.RegistryQuery, text string, _ []float32) ([]domain.SkillHit, error) {
	skill, ok := f.skillsByAsk[text]
	if !ok {
		return nil, nil
	}
	return []domain.SkillHit{{Skill: skill, Score: 1}}, nil
}

func cached(st *fakeStore) *recall.Service {
	c := cache.NewLRU(64)
	return &recall.Service{
		Store: st, Retriever: retrieve.Retriever{Store: st},
		Caches: recall.Caches{Cold: cache.NewColdRenderer(c), Items: cache.NewRetrievalCache(c), Semantic: cache.NewSemanticCache(c)},
	}
}

func resolved() policy.Resolved { return policy.Resolved{Policy: policy.Default(), Version: "pv"} }

// Skills are chosen for the question, so a cached render of one question must
// not be injected into another.
func TestContextCarriesTheSkillsOfItsOwnQuery(t *testing.T) {
	st := &fakeStore{skillsByAsk: map[string]domain.Skill{
		"book a room":  {ID: "sk1", Name: "room-booking", Description: "Books rooms.", Content: "ROOM STEPS", Status: "active"},
		"file expense": {ID: "sk2", Name: "expense-claim", Description: "Files expenses.", Content: "EXPENSE STEPS", Status: "active"},
	}}
	svc := cached(st)
	for query, want := range map[string]string{"book a room": "room-booking", "file expense": "expense-claim"} {
		for range 2 {
			res, err := svc.Recall(context.Background(), alice, recall.Request{Query: query, WithContext: true}, resolved())
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(res.Context.Rendered, want) {
				t.Fatalf("context for %q lacks skill %s:\n%s", query, want, res.Context.Rendered)
			}
		}
	}
}

func TestRecallReusesItemsUntilTheEpochMoves(t *testing.T) {
	st := &fakeStore{hot: 1, facts: []domain.FactHit{{ID: "f1", Kind: "preference", Statement: "Prefers tea", Confidence: 1, ValidFrom: time.Now()}}}
	svc := cached(st)
	var hits []string
	svc.OnCacheHit = func(layer string) { hits = append(hits, layer) }
	ask := func() recall.Result {
		t.Helper()
		res, err := svc.Recall(context.Background(), alice, recall.Request{Query: "tea"}, resolved())
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Items) != 1 || res.Items[0].ID != "f1" || res.Items[0].ValidFrom.IsZero() {
			t.Fatalf("items = %+v", res.Items)
		}
		return res
	}
	if got := ask().Retrieval; got != recall.CacheMiss {
		t.Fatalf("first recall = %s", got)
	}
	reads := st.factReads
	if got := ask().Retrieval; got != recall.CacheHit || st.factReads != reads || len(hits) != 1 {
		t.Fatalf("second recall = %s, reads %d -> %d, hits %v", got, reads, st.factReads, hits)
	}
	st.hot++
	if got := ask().Retrieval; got != recall.CacheMiss || st.factReads == reads {
		t.Fatalf("recall after a write = %s", got)
	}
}

func TestRecallRejectsWhatTheCallerMustFix(t *testing.T) {
	svc := &recall.Service{}
	for name, req := range map[string]recall.Request{
		"budget too small": {Budget: 10}, "budget too large": {Budget: 1 << 20}, "negative top_k": {TopK: -1},
		"confidence": {MinConfidence: 2}, "kind": {Kinds: []string{"nonsense"}},
	} {
		if _, err := svc.Recall(context.Background(), alice, req, resolved()); !recall.IsInvalidRequest(err) {
			t.Errorf("%s: err = %v, want an invalid request", name, err)
		}
	}
	bad := alice
	bad.ScopeKey = "/home/me/project"
	if _, err := svc.Recall(context.Background(), bad, recall.Request{}, resolved()); !recall.IsInvalidRequest(err) {
		t.Errorf("scope key: err = %v", err)
	}
}

func TestStoreFailureIsNotTheCallersFault(t *testing.T) {
	st := &fakeStore{failure: errors.New("connection refused")}
	svc := &recall.Service{Store: st, Retriever: retrieve.Retriever{Store: st}}
	_, err := svc.Recall(context.Background(), alice, recall.Request{Query: "tea"}, resolved())
	if err == nil || recall.IsInvalidRequest(err) {
		t.Fatalf("err = %v, want a store failure", err)
	}
}
