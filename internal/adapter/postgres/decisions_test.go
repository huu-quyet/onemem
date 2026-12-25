package postgres

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
	"github.com/huu-quyet/onemem/internal/usecase/embedding"
)

// register drives the decision register of several users through the journal.
type register struct {
	t  *testing.T
	st *Store
}

type decide struct {
	statement, status, supersedes, scopeKey, retention string
	id                                                 string
}

func (r register) add(scope domain.Scope, d decide) string {
	r.t.Helper()
	if d.id == "" {
		d.id = event.NewUUIDv7()
	}
	ev := noteEvent(scope.TenantID, scope.UserID, scope.SessionID, d.statement)
	ev.EventID, ev.Kind, ev.Note = d.id, event.KindDecision, nil
	ev.Decision = &event.Decision{Status: d.status, Rationale: "because of latency", SupersedesEventID: d.supersedes}
	ev.Extra = map[string]json.RawMessage{
		"x-exp.lesson": json.RawMessage(`{"mistake":"guessed","guard":"measure first"}`),
	}
	if d.scopeKey != "" {
		ev.Extra["x-exp.scope_key"] = json.RawMessage(`"` + d.scopeKey + `"`)
	}
	if d.retention != "" {
		ev.Privacy = &event.Privacy{RetentionClass: d.retention}
	}
	if _, err := r.st.AppendEvents(context.Background(), scope, []event.Event{ev}, false); err != nil {
		r.t.Fatalf("append decision %q: %v", d.statement, err)
	}
	return d.id
}

func (r register) recall(scope domain.Scope, q domain.Query) []string {
	r.t.Helper()
	hits, err := r.st.RecallDecisions(context.Background(), scope, q)
	if err != nil {
		r.t.Fatal(err)
	}
	out := []string{}
	for _, h := range hits {
		out = append(out, h.Statement)
	}
	slices.Sort(out)
	return out
}

func (r register) want(scope domain.Scope, q domain.Query, want ...string) {
	r.t.Helper()
	if got := r.recall(scope, q); !slices.Equal(got, append([]string{}, want...)) {
		r.t.Errorf("recall %+v = %q, want %q", q, got, want)
	}
}

func (r register) lessons(scope domain.Scope) int {
	r.t.Helper()
	rows, err := r.st.Lessons(context.Background(), scope, 200)
	if err != nil {
		r.t.Fatal(err)
	}
	return len(rows)
}

func openRegister(t *testing.T) (register, func(tenant string) domain.Scope, string) {
	t.Helper()
	ctx := context.Background()
	dsn := testpg.DSN(t)
	db := testpg.SQL(t, dsn)
	st, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	other := uuid.Must(uuid.NewV7()).String()
	if _, err := db.Exec(`INSERT INTO onemem.tenants (id, slug, name) VALUES ($1, $2, 'Other')`, other, "other-"+other[24:]); err != nil {
		t.Fatal(err)
	}
	r := register{t: t, st: st}
	return r, func(tenant string) domain.Scope {
		id := uuid.Must(uuid.NewV7()).String()
		if _, err := db.Exec(`INSERT INTO onemem.users (id, tenant_id, external_ref) VALUES ($1, $2, $3)`, id, tenant, id); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO onemem.agents (tenant_id, agent_key, name, adapter) VALUES ($1, 'claude-code', 'Claude Code', 'claude-code') ON CONFLICT DO NOTHING`, tenant); err != nil {
			t.Fatal(err)
		}
		scope := domain.Scope{TenantID: tenant, UserID: id, AgentID: "claude-code", SessionID: uuid.Must(uuid.NewV7()).String()}
		if _, err := st.AppendEvents(ctx, scope, []event.Event{startEvent(tenant, id, scope.SessionID)}, false); err != nil {
			t.Fatal(err)
		}
		return scope
	}, other
}

func TestRecallDecisionsInForce(t *testing.T) {
	r, user, otherTenant := openRegister(t)
	alice, bob, eve := user(auth.SeedTenantID), user(auth.SeedTenantID), user(otherTenant)
	q := domain.Query{Text: "database", Limit: 10}

	first := r.add(alice, decide{statement: "database is mysql", status: "accepted"})
	r.want(alice, q, "database is mysql")
	rows, err := r.st.Decisions(context.Background(), alice, 10)
	if err != nil || len(rows) != 1 || rows[0].ValidFrom == nil {
		t.Fatalf("register = %+v, %v", rows, err)
	}
	held := *rows[0].ValidFrom // the database clock, which the host may not share

	// Neither another user, nor another tenant, nor a proposal retires it.
	r.add(bob, decide{statement: "database is oracle", status: "accepted", supersedes: first})
	r.add(eve, decide{statement: "database is sqlite", status: "accepted", supersedes: first})
	r.add(alice, decide{statement: "database is mongo", status: "proposed", supersedes: first})
	r.add(alice, decide{statement: "database is a text file", status: "rejected"})
	r.want(alice, q, "database is mysql")
	r.want(bob, q, "database is oracle")
	r.want(eve, q, "database is sqlite")
	withProposed := q
	withProposed.Proposed = true
	r.want(alice, withProposed, "database is mongo", "database is mysql")

	r.add(alice, decide{statement: "database is postgres", status: "accepted", supersedes: first})
	r.want(alice, q, "database is postgres")
	asOf := q
	asOf.ValidAt = &held
	r.want(alice, asOf, "database is mysql")

	// The journal still holds every version, and must not answer with them.
	events, err := r.st.RecallEvents(context.Background(), alice, q)
	if err != nil || len(events) != 0 {
		t.Errorf("journal source returned decisions: %+v, %v", events, err)
	}
}

// topicEmbedder puts every text about credentials on one axis and the rest on
// another, whatever words it uses.
type topicEmbedder struct{}

func (topicEmbedder) Model() string { return "topic" }
func (topicEmbedder) Dim() int      { return 1024 }
func (topicEmbedder) Embed(_ context.Context, _ llm.Kind, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, text := range texts {
		out[i] = make([]float32, 1024)
		axis := 1
		if strings.Contains(text, "Vault") || strings.Contains(text, "secrets") {
			axis = 0
		}
		out[i][axis] = 1
	}
	return out, nil
}

func TestDecisionsFoundByMeaning(t *testing.T) {
	ctx := context.Background()
	r, user, _ := openRegister(t)
	alice, bob := user(auth.SeedTenantID), user(auth.SeedTenantID)
	old := r.add(alice, decide{statement: "Vault is optional", status: "accepted"})
	r.add(alice, decide{statement: "Vault holds every credential", status: "accepted", supersedes: old})
	r.add(alice, decide{statement: "charts use Recharts", status: "accepted"})
	r.add(bob, decide{statement: "Vault belongs to bob", status: "accepted"})

	_, before, _ := r.st.Epochs(ctx, alice)
	if _, err := embedding.NewRegistry(r.st, topicEmbedder{}, 64).Backfill(ctx); err != nil {
		t.Fatal(err)
	}
	if _, after, _ := r.st.Epochs(ctx, alice); after == before {
		t.Error("the hot epoch did not move, so cached recalls miss the new vectors")
	}
	pending, err := r.st.PendingRegistryEmbeddings(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range pending {
		if w.Kind == domain.RegistryKindDecision {
			t.Errorf("a decision is still queued after the pass: %+v", w)
		}
	}

	vec, _ := topicEmbedder{}.Embed(ctx, llm.KindQuery, []string{"where do secrets go"})
	hits, err := r.st.RecallDecisionsVector(ctx, alice, domain.Query{Limit: 10}, vec[0])
	if err != nil || len(hits) != 2 || hits[0].Statement != "Vault holds every credential" {
		t.Fatalf("vector recall = %+v, %v; want the live credential decision first, then the chart one", hits, err)
	}
}

func TestReplacementArrivingFirstWins(t *testing.T) {
	r, user, _ := openRegister(t)
	alice := user(auth.SeedTenantID)
	old := event.NewUUIDv7()
	r.add(alice, decide{statement: "queue is kafka", status: "accepted", supersedes: old})
	r.add(alice, decide{id: old, statement: "queue is rabbitmq", status: "accepted"})
	r.want(alice, domain.Query{Text: "queue"}, "queue is kafka")
}

func TestDecisionProjectScope(t *testing.T) {
	r, user, _ := openRegister(t)
	alice := user(auth.SeedTenantID)
	const key = "prj_0123456789abcdef"
	r.add(alice, decide{statement: "linter is strict", status: "accepted", scopeKey: key})
	r.want(alice, domain.Query{Text: "linter"})
	alice.ScopeKey = key
	r.want(alice, domain.Query{Text: "linter"}, "linter is strict")
}

func TestForgetRemovesDecisionsAndLessons(t *testing.T) {
	ctx := context.Background()
	q := domain.Query{Text: "secretplan"}
	for name, selector := range map[string]func(r register, s domain.Scope, eventID string) domain.ForgetSelector{
		"event": func(_ register, _ domain.Scope, id string) domain.ForgetSelector {
			return domain.ForgetSelector{EventIDs: []string{id}}
		},
		"session": func(_ register, s domain.Scope, _ string) domain.ForgetSelector {
			return domain.ForgetSelector{SessionID: s.SessionID}
		},
		"query": func(register, domain.Scope, string) domain.ForgetSelector {
			return domain.ForgetSelector{Query: "secretplan"}
		},
		"before": func(register, domain.Scope, string) domain.ForgetSelector {
			at := time.Now().Add(time.Hour)
			return domain.ForgetSelector{Before: &at}
		},
		"recalled id": func(r register, s domain.Scope, _ string) domain.ForgetSelector {
			hits, err := r.st.RecallDecisions(ctx, s, q)
			if err != nil || len(hits) != 1 {
				r.t.Fatalf("recall before forget: %+v, %v", hits, err)
			}
			return domain.ForgetSelector{FactIDs: []string{hits[0].ID}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, user, _ := openRegister(t)
			alice, bob := user(auth.SeedTenantID), user(auth.SeedTenantID)
			id := r.add(alice, decide{statement: "secretplan is alpha", status: "accepted"})
			r.add(bob, decide{statement: "secretplan is beta", status: "accepted"})
			sel := selector(r, alice, id)

			if _, err := r.st.Forget(ctx, alice, sel, true); err != nil {
				t.Fatal(err)
			}
			r.want(alice, q, "secretplan is alpha") // a dry run changes nothing

			_, before, _ := r.st.Epochs(ctx, alice)
			if _, err := r.st.Forget(ctx, alice, sel, false); err != nil {
				t.Fatal(err)
			}
			r.want(alice, q)
			r.want(bob, q, "secretplan is beta")
			if n := r.lessons(alice); n != 0 {
				t.Errorf("%d lessons outlived the forgotten event", n)
			}
			if _, after, _ := r.st.Epochs(ctx, alice); after == before {
				t.Error("the hot epoch did not move, so cached recalls keep the decision")
			}
		})
	}
}

func TestPurgeRemovesShortRetentionDecisions(t *testing.T) {
	r, user, _ := openRegister(t)
	alice := user(auth.SeedTenantID)
	r.add(alice, decide{statement: "retention case short", status: "accepted", retention: "short"})
	r.add(alice, decide{statement: "retention case plain", status: "accepted"})
	res, err := r.st.PurgeShortRetention(context.Background(), alice.TenantID, 100, -time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if res.Decisions != 1 || res.Lessons != 1 {
		t.Errorf("purged %d decisions and %d lessons, want 1 and 1", res.Decisions, res.Lessons)
	}
	r.want(alice, domain.Query{Text: "retention"}, "retention case plain")
}
