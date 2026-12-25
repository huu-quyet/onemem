package recall_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/usecase/recall"
)

func TestRecallHabits(t *testing.T) {
	now := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	st := &fakeStore{habits: []domain.Habit{
		{Kind: "collaborator", Name: "Lan", Aliases: []string{"chị Lan"}, Count: 7, EventID: "e1"},
		{Kind: "collaborator", Name: "Minh", Count: 3, EventID: "e2"},
		{Kind: "tool_usage", Name: "export", Count: 2, EventID: "e3"},
	}}
	svc := cached(st)
	svc.Now = func() time.Time { return now }
	ask := func(kinds ...string) recall.Result {
		t.Helper()
		res, err := svc.Recall(context.Background(), alice, recall.Request{Query: "report", Kinds: kinds, WithContext: true}, resolved())
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	if ask(); st.habitQuery != nil {
		t.Error("habits were read without being asked for")
	}
	res := ask("habit")
	if st.factReads != 1 { // the default recall above
		t.Errorf("a habit recall read facts")
	}
	if q := st.habitQuery; q.MinCount != 2 || !q.Since.Equal(now.AddDate(0, 0, -90)) {
		t.Errorf("query = %+v", q)
	}
	if len(res.Items) != 2 || res.Items[0].Kind != "habit" || len(res.Items[0].EventIDs) != 2 {
		t.Fatalf("items = %+v", res.Items)
	}
	const want = "Frequent collaborator: Lan (also called chị Lan), Minh"
	if res.Items[0].Content != want || !strings.Contains(res.Context.Rendered, want) {
		t.Errorf("content = %q, context:\n%s", res.Items[0].Content, res.Context.Rendered)
	}

	// The next turn changes the habits without moving an epoch.
	st.habits = st.habits[1:]
	if res := ask("habit"); strings.Contains(res.Context.Rendered, "Lan") {
		t.Errorf("a cached context kept the old habits:\n%s", res.Context.Rendered)
	}
}
