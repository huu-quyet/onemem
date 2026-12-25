package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
)

// work appends one event of a turn that used the given entities.
func (r register) work(scope domain.Scope, turn, retention string, entities ...domain.Entity) event.Event {
	r.t.Helper()
	ev := noteEvent(scope.TenantID, scope.UserID, scope.SessionID, "worked")
	ev.TurnID = turn
	raw, err := json.Marshal(entities)
	if err != nil {
		r.t.Fatal(err)
	}
	ev.Extra = map[string]json.RawMessage{domain.EntitiesKey: raw}
	if scope.ScopeKey != "" {
		ev.Extra["x-exp.scope_key"] = json.RawMessage(`"` + scope.ScopeKey + `"`)
	}
	if retention != "" {
		ev.Privacy = &event.Privacy{RetentionClass: retention}
	}
	r.append(scope, ev)
	return ev
}

func (r register) append(scope domain.Scope, ev event.Event) {
	r.t.Helper()
	if _, err := r.st.AppendEvents(context.Background(), scope, []event.Event{ev}, false); err != nil {
		r.t.Fatal(err)
	}
}

func (r register) wantHabits(scope domain.Scope, q domain.HabitQuery, want ...string) {
	r.t.Helper()
	rows, err := r.st.Habits(context.Background(), scope, q)
	if err != nil {
		r.t.Fatal(err)
	}
	got := []string{}
	for _, h := range rows {
		got = append(got, fmt.Sprintf("%s %s=%d", h.Kind, h.Name, h.Count))
	}
	if !slices.Equal(got, append([]string{}, want...)) {
		r.t.Errorf("habits %+v = %q, want %q", q, got, want)
	}
}

var (
	lan   = domain.Entity{Kind: "collaborator", Type: "user", ID: "1", Name: "Lan"}
	minh  = domain.Entity{Kind: "collaborator", Type: "user", ID: "2", Name: "Minh"}
	board = domain.Entity{Kind: "workspace", Type: "list", ID: "1", Name: "Board"}
)

func TestHabitsCountTurns(t *testing.T) {
	r, user, otherTenant := openRegister(t)
	alice, bob, eve := user(auth.SeedTenantID), user(auth.SeedTenantID), user(otherTenant)

	first := r.work(alice, "t1", "", lan, minh)
	r.work(alice, "t1", "", lan) // a second event of the same turn
	r.append(alice, first)       // a retry
	called := lan
	called.Alias = "chị Lan"
	r.work(alice, "t2", "", called, board)
	r.work(bob, "t1", "", minh)
	r.work(eve, "t1", "", minh)

	r.wantHabits(alice, domain.HabitQuery{}, "collaborator Lan=2", "collaborator Minh=1", "workspace Board=1")
	r.wantHabits(alice, domain.HabitQuery{MinCount: 2}, "collaborator Lan=2")
	r.wantHabits(alice, domain.HabitQuery{PerKind: 1}, "collaborator Lan=2", "workspace Board=1")
	r.wantHabits(alice, domain.HabitQuery{Kind: "workspace"}, "workspace Board=1")
	r.wantHabits(alice, domain.HabitQuery{Type: "user", MinCount: 2}, "collaborator Lan=2")
	r.wantHabits(alice, domain.HabitQuery{AgentID: "other-agent"})
	future := time.Now().Add(time.Hour)
	r.wantHabits(alice, domain.HabitQuery{Since: &future})
	r.wantHabits(bob, domain.HabitQuery{}, "collaborator Minh=1")
	r.wantHabits(eve, domain.HabitQuery{}, "collaborator Minh=1")

	rows, _ := r.st.Habits(context.Background(), alice, domain.HabitQuery{MinCount: 2})
	if len(rows) != 1 || !slices.Equal(rows[0].Aliases, []string{"chị Lan"}) {
		t.Errorf("aliases = %+v", rows)
	}
}

func TestHabitsStayInTheirProject(t *testing.T) {
	r, user, _ := openRegister(t)
	alice := user(auth.SeedTenantID)
	inProject := alice
	inProject.ScopeKey = "prj_0123456789abcdef"
	r.work(inProject, "t1", "", board)
	r.work(alice, "t2", "", lan)
	r.wantHabits(alice, domain.HabitQuery{}, "collaborator Lan=1")
	r.wantHabits(inProject, domain.HabitQuery{}, "collaborator Lan=1", "workspace Board=1")
}

func TestForgetTakesItsShareOfAHabit(t *testing.T) {
	ctx := context.Background()
	at := time.Now().Add(time.Hour)
	for name, tc := range map[string]struct {
		sel  func(s domain.Scope, first event.Event) domain.ForgetSelector
		want []string
	}{
		"one event of a turn another event supports": {
			sel: func(_ domain.Scope, first event.Event) domain.ForgetSelector {
				return domain.ForgetSelector{EventIDs: []string{first.EventID}}
			},
			want: []string{"collaborator Lan=2", "collaborator Minh=1"},
		},
		"name": {
			sel:  func(domain.Scope, event.Event) domain.ForgetSelector { return domain.ForgetSelector{Query: " minh "} },
			want: []string{"collaborator Lan=2"},
		},
		"part of a name": {
			sel:  func(domain.Scope, event.Event) domain.ForgetSelector { return domain.ForgetSelector{Query: "min"} },
			want: []string{"collaborator Lan=2", "collaborator Minh=1"},
		},
		"session": {sel: func(s domain.Scope, _ event.Event) domain.ForgetSelector {
			return domain.ForgetSelector{SessionID: s.SessionID}
		}},
		"before": {sel: func(domain.Scope, event.Event) domain.ForgetSelector { return domain.ForgetSelector{Before: &at} }},
	} {
		t.Run(name, func(t *testing.T) {
			r, user, _ := openRegister(t)
			alice, bob := user(auth.SeedTenantID), user(auth.SeedTenantID)
			first := r.work(alice, "t1", "", lan)
			r.work(alice, "t1", "", lan)
			r.work(alice, "t2", "", lan)
			r.work(alice, "t3", "", minh)
			r.work(bob, "t1", "", minh)
			if _, err := r.st.Forget(ctx, alice, tc.sel(alice, first), false); err != nil {
				t.Fatal(err)
			}
			r.wantHabits(alice, domain.HabitQuery{}, tc.want...)
			r.wantHabits(bob, domain.HabitQuery{}, "collaborator Minh=1")
		})
	}
}

func TestPurgeRemovesShortRetentionHabits(t *testing.T) {
	r, user, _ := openRegister(t)
	alice := user(auth.SeedTenantID)
	r.work(alice, "t1", "short", lan, board)
	r.work(alice, "t2", "", minh)
	res, err := r.st.PurgeShortRetention(context.Background(), alice.TenantID, 100, -time.Hour)
	if err != nil || res.Habits != 2 {
		t.Fatalf("purge = %+v, %v; want 2 observations", res, err)
	}
	r.wantHabits(alice, domain.HabitQuery{}, "collaborator Minh=1")
}
