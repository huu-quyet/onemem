package recall_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/usecase/recall"
)

func TestRecallDecisionsByKind(t *testing.T) {
	accepted := domain.DecisionHit{Decision: domain.Decision{ID: "d1", Statement: "deploy blue-green", Rationale: "fast rollback", Status: domain.DecisionAccepted}}
	proposed := domain.DecisionHit{Decision: domain.Decision{ID: "d2", Statement: "deploy on fridays", Status: domain.DecisionProposed}}
	for name, tc := range map[string]struct {
		kinds             []string
		register, propose bool
		facts, lessons    bool
	}{
		"default":        {register: true, facts: true, lessons: true},
		"fact only":      {kinds: []string{"fact"}, facts: true},
		"decision only":  {kinds: []string{"decision"}, register: true, propose: true},
		"decision, fact": {kinds: []string{"decision", "fact"}, register: true, propose: true, facts: true},
		"narrowed":       {kinds: []string{"decision", "preference"}, register: true, propose: true, facts: true},
		"lesson only":    {kinds: []string{"lesson"}, lessons: true},
		"profile":        {kinds: []string{"profile"}},
	} {
		t.Run(name, func(t *testing.T) {
			st := &fakeStore{decisions: []domain.DecisionHit{accepted, proposed}}
			res, err := cached(st).Recall(context.Background(), alice, recall.Request{Query: "deploy", Kinds: tc.kinds, WithContext: true}, resolved())
			if err != nil {
				t.Fatal(err)
			}
			if got := st.decisionQuery != nil; got != tc.register {
				t.Fatalf("register read = %v, want %v", got, tc.register)
			}
			if tc.register && st.decisionQuery.Proposed != tc.propose {
				t.Errorf("proposed asked = %v, want %v", st.decisionQuery.Proposed, tc.propose)
			}
			if got := st.factReads > 0; got != tc.facts {
				t.Errorf("facts read = %v, want %v", got, tc.facts)
			}
			if got := st.lessonReads > 0; got != tc.lessons {
				t.Errorf("lessons read = %v, want %v", got, tc.lessons)
			}
			if tc.register {
				i := slices.IndexFunc(res.Items, func(it recall.Item) bool { return it.ID == "d1" })
				if i < 0 || res.Items[i].Kind != "decision" || res.Items[i].Status != domain.DecisionAccepted {
					t.Fatalf("items = %+v", res.Items)
				}
				if !strings.Contains(res.Context.Rendered, "Reason: fast rollback") {
					t.Errorf("context lacks the decision:\n%s", res.Context.Rendered)
				}
			}
			// Injected text reads as settled, so a proposal never reaches it.
			if strings.Contains(res.Context.Rendered, "fridays") {
				t.Errorf("a proposed decision was injected:\n%s", res.Context.Rendered)
			}
		})
	}
}
