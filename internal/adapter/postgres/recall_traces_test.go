package postgres

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
)

// traceItem is the id of a memory that only the trace still names.
const traceItem = "0190a1b2-0000-7000-8000-00000000000f"

func (r register) addTrace(s domain.Scope, t domain.RecallTrace) string {
	r.t.Helper()
	t.ID, t.UserID = event.NewUUIDv7(), s.UserID
	if t.CreatedAt.IsZero() {
		t.CreatedAt = time.Now()
	}
	if err := r.st.SaveRecallTraces(context.Background(), s.TenantID, []domain.RecallTrace{t}, 24*time.Hour); err != nil {
		r.t.Fatal(err)
	}
	return t.ID
}

func (r register) traces(s domain.Scope) []string {
	r.t.Helper()
	rows, err := r.st.RecallTraces(context.Background(), s, domain.RecallTraceQuery{})
	if err != nil {
		r.t.Fatal(err)
	}
	ids := []string{}
	for _, t := range rows {
		ids = append(ids, t.ID)
	}
	return ids
}

// A trace and its feedback belong to one user of one tenant, for reads and writes.
func TestRecallTracesStayWithTheirUser(t *testing.T) {
	ctx := context.Background()
	r, user, other := openRegister(t)
	alice, bob, mallory := user(auth.SeedTenantID), user(auth.SeedTenantID), user(other)
	id := r.addTrace(alice, domain.RecallTrace{
		SessionID: "chat-1", Kinds: []string{"fact"}, Latency: 12 * time.Millisecond, Cache: "c3",
		Items: []domain.TracedItem{{ID: "habit:tool", Kind: "habit", Rank: 1, Score: 1}, {ID: "i-2", Kind: "fact", Rank: 2, Sources: []string{"fts"}}},
	})
	for name, s := range map[string]domain.Scope{"another user": bob, "another tenant": mallory} {
		if got := r.traces(s); len(got) != 0 {
			t.Errorf("%s lists %v", name, got)
		}
		if _, err := r.st.RecallTrace(ctx, s, id); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("%s reads the trace: %v", name, err)
		}
		if err := r.st.SaveRecallFeedback(ctx, s, id, nil, "wrong"); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("%s judges the trace: %v", name, err)
		}
	}

	if err := r.st.SaveRecallFeedback(ctx, alice, id, []string{"i-2", "i-9"}, "wrong"); !errors.Is(err, domain.ErrItemNotInRecall) {
		t.Fatalf("an item that was not recalled: %v", err)
	}
	for _, verdict := range []string{"wrong", "useful"} { // the second replaces the first
		if err := r.st.SaveRecallFeedback(ctx, alice, id, []string{"i-2", "i-2"}, verdict); err != nil {
			t.Fatal(err)
		}
	}
	got, err := r.st.RecallTrace(ctx, alice, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Feedback) != 1 || got.Feedback[0].ItemID != "i-2" || got.Feedback[0].Verdict != "useful" || got.Feedback[0].CreatedAt.IsZero() {
		t.Errorf("feedback = %+v", got.Feedback)
	}
	if got.Latency != 12*time.Millisecond || got.Cache != "c3" || len(got.Items) != 2 || !slices.Equal(got.Items[1].Sources, []string{"fts"}) {
		t.Errorf("trace = %+v", got)
	}
}

func TestRecallTracesFilterByTurnAndRun(t *testing.T) {
	ctx := context.Background()
	r, user, _ := openRegister(t)
	alice, bob := user(auth.SeedTenantID), user(auth.SeedTenantID)
	first := r.addTrace(alice, domain.RecallTrace{SessionID: "chat-1", TurnID: "t-1", RunID: "planner"})
	second := r.addTrace(alice, domain.RecallTrace{SessionID: "chat-1", TurnID: "t-1", RunID: "writer"})
	third := r.addTrace(alice, domain.RecallTrace{SessionID: "chat-2", TurnID: "t-1", RunID: "planner"})
	r.addTrace(alice, domain.RecallTrace{SessionID: "chat-1"})
	r.addTrace(bob, domain.RecallTrace{SessionID: "chat-1", TurnID: "t-1", RunID: "planner"})
	for name, tc := range map[string]struct {
		q    domain.RecallTraceQuery
		want []string
	}{
		"turn":            {domain.RecallTraceQuery{TurnID: "t-1"}, []string{third, second, first}},
		"run":             {domain.RecallTraceQuery{RunID: "writer"}, []string{second}},
		"turn of session": {domain.RecallTraceQuery{SessionID: "chat-1", TurnID: "t-1"}, []string{second, first}},
		"turn and run":    {domain.RecallTraceQuery{SessionID: "chat-1", TurnID: "t-1", RunID: "planner"}, []string{first}},
		"next page":       {domain.RecallTraceQuery{TurnID: "t-1", Before: second}, []string{first}},
		"unknown turn":    {domain.RecallTraceQuery{TurnID: "t-9"}, []string{}},
	} {
		rows, err := r.st.RecallTraces(ctx, alice, tc.q)
		if err != nil {
			t.Fatal(err)
		}
		got := []string{}
		for _, row := range rows {
			got = append(got, row.ID)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
	got, err := r.st.RecallTrace(ctx, alice, second)
	if err != nil || got.TurnID != "t-1" || got.RunID != "writer" {
		t.Errorf("trace = %+v, %v", got, err)
	}
}

func TestForgetRemovesTracesThatNameTheMemory(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		trace    func(s domain.Scope, eventID string) domain.RecallTrace
		selector func(s domain.Scope, eventID string) domain.ForgetSelector
	}{
		"event": {
			func(_ domain.Scope, id string) domain.RecallTrace {
				return domain.RecallTrace{SourceEventIDs: []string{id}}
			},
			func(_ domain.Scope, id string) domain.ForgetSelector {
				return domain.ForgetSelector{EventIDs: []string{id}}
			},
		},
		"item": {
			func(domain.Scope, string) domain.RecallTrace {
				return domain.RecallTrace{Items: []domain.TracedItem{{ID: traceItem}}}
			},
			func(domain.Scope, string) domain.ForgetSelector {
				return domain.ForgetSelector{FactIDs: []string{traceItem}}
			},
		},
		"session of the memory": {
			func(_ domain.Scope, id string) domain.RecallTrace {
				return domain.RecallTrace{SourceEventIDs: []string{id}}
			},
			func(s domain.Scope, _ string) domain.ForgetSelector {
				return domain.ForgetSelector{SessionID: s.SessionID}
			},
		},
		"session that asked": {
			func(s domain.Scope, _ string) domain.RecallTrace { return domain.RecallTrace{SessionID: s.SessionID} },
			func(s domain.Scope, _ string) domain.ForgetSelector {
				return domain.ForgetSelector{SessionID: s.SessionID}
			},
		},
		"query": {
			func(_ domain.Scope, id string) domain.RecallTrace {
				return domain.RecallTrace{SourceEventIDs: []string{id}}
			},
			func(domain.Scope, string) domain.ForgetSelector { return domain.ForgetSelector{Query: "secretplan"} },
		},
		"before": {
			func(domain.Scope, string) domain.RecallTrace { return domain.RecallTrace{} },
			func(domain.Scope, string) domain.ForgetSelector {
				at := time.Now().Add(time.Hour)
				return domain.ForgetSelector{Before: &at}
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, user, _ := openRegister(t)
			alice, bob := user(auth.SeedTenantID), user(auth.SeedTenantID)
			eventID := r.add(alice, decide{statement: "secretplan is alpha", status: "accepted"})
			id := r.addTrace(alice, tc.trace(alice, eventID))
			if err := r.st.SaveRecallFeedback(ctx, alice, id, nil, "useful"); err != nil {
				t.Fatal(err)
			}
			var keep []string
			if name != "before" {
				keep = append(keep, r.addTrace(alice, domain.RecallTrace{SessionID: "unrelated", SourceEventIDs: []string{event.NewUUIDv7()}}))
			}
			others := r.addTrace(bob, tc.trace(alice, eventID))

			if _, err := r.st.Forget(ctx, alice, tc.selector(alice, eventID), true); err != nil {
				t.Fatal(err)
			}
			if got := r.traces(alice); !slices.Contains(got, id) {
				t.Fatal("a dry run removed the trace")
			}
			if _, err := r.st.Forget(ctx, alice, tc.selector(alice, eventID), false); err != nil {
				t.Fatal(err)
			}
			if got := r.traces(alice); !slices.Equal(got, append([]string{}, keep...)) {
				t.Errorf("traces after forget = %v, want %v", got, keep)
			}
			if got := r.traces(bob); !slices.Equal(got, []string{others}) {
				t.Errorf("another user's traces changed: %v", got)
			}
		})
	}
}

// Saving a trace is what ages out the old ones of the same tenant.
func TestOldTracesArePurged(t *testing.T) {
	r, user, other := openRegister(t)
	alice, mallory := user(auth.SeedTenantID), user(other)
	old := time.Now().Add(-48 * time.Hour)
	r.addTrace(alice, domain.RecallTrace{CreatedAt: old}) // purged by its own write
	fresh := r.addTrace(alice, domain.RecallTrace{})
	if got := r.traces(alice); !slices.Equal(got, []string{fresh}) {
		t.Errorf("traces = %v, want only %s", got, fresh)
	}
	if got := r.traces(mallory); len(got) != 0 {
		t.Errorf("another tenant has %v", got)
	}
}
