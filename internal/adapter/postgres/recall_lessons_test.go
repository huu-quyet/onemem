package postgres

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
)

func (r register) addLesson(scope domain.Scope, statement, guard, scopeKey string) {
	r.t.Helper()
	ev := noteEvent(scope.TenantID, scope.UserID, scope.SessionID, statement)
	ev.EventID = event.NewUUIDv7()
	raw, _ := json.Marshal(map[string]string{"guard": guard})
	ev.Extra = map[string]json.RawMessage{"x-exp.lesson": raw}
	if scopeKey != "" {
		ev.Extra["x-exp.scope_key"] = json.RawMessage(`"` + scopeKey + `"`)
	}
	if _, err := r.st.AppendEvents(context.Background(), scope, []event.Event{ev}, false); err != nil {
		r.t.Fatalf("append lesson: %v", err)
	}
}

func (r register) recallLessons(scope domain.Scope, text string) []domain.LessonHit {
	r.t.Helper()
	hits, err := r.st.RecallLessons(context.Background(), scope, domain.Query{Text: text})
	if err != nil {
		r.t.Fatal(err)
	}
	return hits
}

// A lesson stays with its user, its tenant and its project.
func TestRecallLessonsScope(t *testing.T) {
	r, user, other := openRegister(t)
	alice, bob, mallory := user(auth.SeedTenantID), user(auth.SeedTenantID), user(other)
	const key = "prj_0123456789abcdef"
	r.addLesson(alice, "import failed", "check the kestrel quota", "")
	r.addLesson(alice, "build failed", "pin the kestrel compiler", key)
	if got := r.recallLessons(alice, "kestrel"); len(got) != 1 || got[0].Guard != "check the kestrel quota" {
		t.Fatalf("outside the project: %+v", got)
	}
	inside := alice
	inside.ScopeKey = key
	if got := r.recallLessons(inside, "kestrel"); len(got) != 2 {
		t.Fatalf("inside the project: %+v", got)
	}
	for name, s := range map[string]domain.Scope{"another user": bob, "another tenant": mallory} {
		if got := r.recallLessons(s, "kestrel"); len(got) != 0 {
			t.Errorf("%s reads %+v", name, got)
		}
	}
}

func TestForgetByRecalledLessonID(t *testing.T) {
	r, user, _ := openRegister(t)
	alice, bob := user(auth.SeedTenantID), user(auth.SeedTenantID)
	r.addLesson(alice, "import failed", "check the kestrel quota", "")
	sel := domain.ForgetSelector{FactIDs: []string{r.recallLessons(alice, "kestrel")[0].ID}}
	if _, err := r.st.Forget(context.Background(), bob, sel, false); err != nil {
		t.Fatal(err)
	}
	if got := r.recallLessons(alice, "kestrel"); len(got) != 1 {
		t.Fatalf("another user removed the lesson: %+v", got)
	}
	if _, err := r.st.Forget(context.Background(), alice, sel, false); err != nil {
		t.Fatal(err)
	}
	if got := r.recallLessons(alice, "kestrel"); len(got) != 0 {
		t.Fatalf("the lesson outlived its forget: %+v", got)
	}
}
