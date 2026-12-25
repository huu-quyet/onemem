package consolidate

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/usecase/extract"
)

// say stores one user turn in a session of its own and extracts it.
func say(t *testing.T, st *postgres.Store, w *Worker, project, text string) (session string, stats Stats) {
	t.Helper()
	scope := workerScope()
	session = event.NewUUIDv7()
	evs := make([]event.Event, 2)
	for i, kind := range []event.Kind{event.KindSessionStart, event.KindTurn} {
		evs[i] = event.Event{SchemaVersion: 1, EventID: event.NewUUIDv7(), TenantID: scope.TenantID, UserID: scope.UserID,
			AgentID: "codex", SessionID: session, Kind: kind, Ts: time.Now().UTC().Format(time.RFC3339Nano)}
		if project != "" {
			evs[i].Extra = map[string]json.RawMessage{"x-exp.scope_key": json.RawMessage(fmt.Sprintf("%q", project))}
		}
	}
	evs[1].Role, evs[1].Content = event.RoleUser, &text
	if _, err := st.AppendEvents(context.Background(), scope, evs, false); err != nil {
		t.Fatal(err)
	}
	return session, extractAgain(t, w, session)
}

func extractAgain(t *testing.T, w *Worker, session string) Stats {
	t.Helper()
	stats, err := w.Extract(context.Background(), workerScope(), domain.Job{Trigger: "manual", SessionID: session})
	if err != nil {
		t.Fatal(err)
	}
	return stats
}

func statements(t *testing.T, st *postgres.Store) []string {
	t.Helper()
	facts, err := st.ListFacts(context.Background(), workerScope())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range facts {
		out = append(out, f.Statement)
	}
	slices.Sort(out)
	return out
}

func autoAccept(st *postgres.Store) *Worker {
	return New(st, extract.New(extract.Config{}), Config{Owner: "t", Batch: 4, Rules: Rules{AutoAccept: true, MinConfidence: 0.5}})
}

func TestStatementThatIsTrueAgain(t *testing.T) {
	st := openStore(t)
	w := autoAccept(st)
	first, _ := say(t, st, w, "", "My name is Alice")
	say(t, st, w, "", "My name is Bob")
	extractAgain(t, w, first)
	if got := statements(t, st); !slices.Equal(got, []string{"Name: Bob"}) {
		t.Fatalf("after extracting the first session again: %q", got)
	}
	say(t, st, w, "", "My name is Alice")
	if got := statements(t, st); !slices.Equal(got, []string{"Name: Alice"}) {
		t.Fatalf("after the name changed back: %q", got)
	}
}

func TestSmallTalkDoesNotReplaceFacts(t *testing.T) {
	st := openStore(t)
	w := autoAccept(st)
	for _, text := range []string{"My name is Alice", "I'm going to lunch", "I am working on the parser", "I like green tea",
		"I prefer dark mode", "My email is a@example.com", "Please write to support@vendor.example about it"} {
		say(t, st, w, "", text)
	}
	want := []string{"Email: a@example.com", "I like green tea", "I prefer dark mode", "Name: Alice"}
	if got := statements(t, st); !slices.Equal(got, want) {
		t.Fatalf("facts = %q, want %q", got, want)
	}
}

func TestSameStatementInTwoProjects(t *testing.T) {
	st := openStore(t)
	w := autoAccept(st)
	for _, project := range []string{"prj_aaaaaaaaaaaaaaaa", "prj_bbbbbbbbbbbbbbbb"} {
		if _, stats := say(t, st, w, project, "Remember that the staging port is 9443"); stats.Accepted != 1 {
			t.Fatalf("%s: %+v", project, stats)
		}
		scope := workerScope()
		scope.ScopeKey = project
		hits, err := st.RecallFacts(context.Background(), scope, domain.Query{Text: "staging port"})
		if err != nil || len(hits) != 1 {
			t.Fatalf("%s recalls %d facts, %v", project, len(hits), err)
		}
	}
}
