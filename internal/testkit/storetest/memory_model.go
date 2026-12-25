package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
)

// RunMemoryModel exercises the memory-model completion surface: typed profiles,
// the decision and lesson registers, project scope keys, and semantic forget.
// It runs against both backends so a query that only works on one of them fails
// the contract.
func RunMemoryModel(t *testing.T, open Factory) {
	t.Helper()
	ctx := context.Background()
	run := fmt.Sprintf("%d", time.Now().UnixNano())

	t.Run("profile versions are immutable and user scoped", func(t *testing.T) {
		st := open(t)
		scope := scopeFor("codex")
		first, err := st.PutProfile(ctx, scope, domain.ProfileInput{
			Content:  []byte(`{"role":"reviewer","stack":["go"]}`),
			Rendered: "- role: reviewer\n",
		})
		if err != nil {
			t.Fatalf("put profile: %v", err)
		}
		second, err := st.PutProfile(ctx, scope, domain.ProfileInput{
			Content: []byte(`{"role":"maintainer"}`), Rendered: "- role: maintainer\n",
		})
		if err != nil {
			t.Fatalf("put profile: %v", err)
		}
		if second.Version != first.Version+1 {
			t.Fatalf("version = %d, want %d", second.Version, first.Version+1)
		}
		active, found, err := st.ActiveProfile(ctx, scope)
		if err != nil || !found {
			t.Fatalf("active profile: %v found=%v", err, found)
		}
		if active.ID != second.ID || active.TokenCount == 0 {
			t.Fatalf("active profile = %+v", active)
		}
		var content map[string]any
		if err := json.Unmarshal(active.Content, &content); err != nil {
			t.Fatalf("content: %v", err)
		}
		if content["role"] != "maintainer" {
			t.Fatalf("content = %v", content)
		}

		other := scope
		other.AgentID = "codex-other"
		if _, found, err := st.ActiveProfile(ctx, other); err != nil || found {
			t.Fatalf("profile leaked to another agent: found=%v err=%v", found, err)
		}

		everyAgent := scope
		everyAgent.AgentID = ""
		shared, err := st.PutProfile(ctx, everyAgent, domain.ProfileInput{
			Content: []byte(`{"language":"vi"}`), Rendered: "- language: vi\n",
		})
		if err != nil {
			t.Fatalf("put the user's profile: %v", err)
		}
		for name, want := range map[string]struct {
			scope domain.Scope
			id    string
		}{
			"an agent without its own profile gets the user's": {other, shared.ID},
			"an agent's own profile wins":                      {scope, second.ID},
			"no agent gets the user's, not an agent's":         {everyAgent, shared.ID},
		} {
			got, found, err := st.ActiveProfile(ctx, want.scope)
			if err != nil || !found || got.ID != want.id {
				t.Fatalf("%s: got %q found=%v err=%v, want %q", name, got.ID, found, err, want.id)
			}
		}
	})

	t.Run("decisions carry server confirmation and project scope", func(t *testing.T) {
		st := open(t)
		scope := scopeFor("codex")
		scopeKey := projectKey(run, "a")
		sessionID := event.NewUUIDv7()
		appendSession(t, ctx, st, scope, sessionID, run)

		// Alternatives are optional: a bare decision is the common case.
		bare := decisionEvent(scope, sessionID, run, "decision without alternatives", scopeKey, "")
		bare.Decision.Alternatives = nil
		if _, err := st.AppendEvents(ctx, scope, []event.Event{bare}, false); err != nil {
			t.Fatalf("append decision without alternatives: %v", err)
		}

		ev := decisionEvent(scope, sessionID, run, "blue-green deploys", scopeKey, scope.UserID)
		if _, err := st.AppendEvents(ctx, scope, []event.Event{ev}, false); err != nil {
			t.Fatalf("append decision: %v", err)
		}
		rows, err := st.Decisions(ctx, scope, 50)
		if err != nil {
			t.Fatalf("decisions: %v", err)
		}
		var got domain.Decision
		for _, d := range rows {
			if d.EventID == ev.EventID {
				got = d
			}
		}
		if got.ID == "" {
			t.Fatal("decision was not projected")
		}
		if got.Scope != "project" || got.ScopeKey != scopeKey {
			t.Fatalf("decision scope = %q key=%q", got.Scope, got.ScopeKey)
		}
		if got.ConfirmedBy != scope.UserID {
			t.Fatalf("confirmed_by = %v, want %s", got.ConfirmedBy, scope.UserID)
		}
		if got.Topic != "storage" || got.Status != "accepted" {
			t.Fatalf("decision = %+v", got)
		}

		lessonEvent := ev
		lessonEvent.EventID = event.NewUUIDv7()
		lessonEvent.Kind = event.KindNote
		lessonEvent.Decision = nil
		lessonEvent.Content = strPtr("lesson " + run)
		lessonEvent.Extra["x-exp.lesson"] = json.RawMessage(`{"mistake":"retried without a lock","guard":"lock before retry"}`)
		if _, err := st.AppendEvents(ctx, scope, []event.Event{lessonEvent}, false); err != nil {
			t.Fatalf("append lesson: %v", err)
		}
		lessons, err := st.Lessons(ctx, scope, 50)
		if err != nil {
			t.Fatalf("lessons: %v", err)
		}
		var found bool
		for _, l := range lessons {
			if l.EventID == lessonEvent.EventID {
				found = true
				if l.Guard != "lock before retry" || l.Mistake != "retried without a lock" {
					t.Fatalf("lesson = %+v", l)
				}
			}
		}
		if !found {
			t.Fatal("lesson was not projected")
		}
	})

	t.Run("semantic forget previews by default", func(t *testing.T) {
		st := open(t)
		scope := scopeFor("codex")
		sessionID := event.NewUUIDv7()
		appendSession(t, ctx, st, scope, sessionID, run)
		appendNote(t, ctx, st, scope, sessionID, "retention "+run+" uses short windows")

		preview, err := st.Forget(ctx, scope, domain.ForgetSelector{Query: "retention " + run}, true)
		if err != nil {
			t.Fatalf("dry-run forget: %v", err)
		}
		if preview.FactsClosed == 0 || preview.ReceiptID == "" {
			t.Fatalf("preview receipt = %+v", preview)
		}
		hits, err := st.RecallFacts(ctx, scope, domain.Query{Text: "retention " + run, Limit: 5})
		if err != nil {
			t.Fatalf("recall after preview: %v", err)
		}
		if len(hits) == 0 {
			t.Fatal("dry run deleted the fact")
		}

		real, err := st.Forget(ctx, scope, domain.ForgetSelector{Query: "retention " + run}, false)
		if err != nil {
			t.Fatalf("forget: %v", err)
		}
		if real.FactsClosed == 0 {
			t.Fatalf("real forget closed nothing: %+v", real)
		}
		hits, err = st.RecallFacts(ctx, scope, domain.Query{Text: "retention " + run, Limit: 5})
		if err != nil {
			t.Fatalf("recall after forget: %v", err)
		}
		if len(hits) != 0 {
			t.Fatalf("fact survived forget: %+v", hits)
		}
	})

	t.Run("embedding write lands once and never on a forgotten fact", func(t *testing.T) {
		st := open(t)
		scope := scopeFor("codex")
		sessionID := event.NewUUIDv7()
		appendSession(t, ctx, st, scope, sessionID, run)
		appendNote(t, ctx, st, scope, sessionID, "embedwrite "+run+" first")
		appendNote(t, ctx, st, scope, sessionID, "embedwrite "+run+" second")

		meta, err := st.IndexMeta(ctx)
		if err != nil {
			t.Fatalf("index meta: %v", err)
		}
		vec := make([]float32, meta.Dim)
		vec[0] = 1
		pending, err := st.PendingEmbeddings(ctx, 100)
		if err != nil {
			t.Fatalf("pending: %v", err)
		}
		var ids []string
		for _, it := range pending {
			text, err := st.FactStatement(ctx, scope, it.FactID)
			if err == nil && strings.Contains(text, "embedwrite "+run) {
				ids = append(ids, it.FactID)
			}
		}
		if len(ids) != 2 {
			t.Fatalf("pending facts for this run = %d, want 2", len(ids))
		}

		if err := st.SetFactEmbedding(ctx, scope, ids[0], meta.Model, vec); err != nil {
			t.Fatalf("first write: %v", err)
		}
		if err := st.SetFactEmbedding(ctx, scope, ids[0], meta.Model, vec); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("second write = %v, want ErrNotFound", err)
		}

		// A fact forgotten between the worker's read and its write must not get
		// its vector back.
		if _, err := st.Forget(ctx, scope, domain.ForgetSelector{FactIDs: []string{ids[1]}}, false); err != nil {
			t.Fatalf("forget: %v", err)
		}
		if err := st.SetFactEmbedding(ctx, scope, ids[1], meta.Model, vec); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("write to forgotten fact = %v, want ErrNotFound", err)
		}
	})

	t.Run("forget before closes older facts only", func(t *testing.T) {
		st := open(t)
		scope := scopeFor("codex")
		sessionID := event.NewUUIDv7()
		appendSession(t, ctx, st, scope, sessionID, run)
		appendNote(t, ctx, st, scope, sessionID, "cutoff-"+run+" deployment checklist")

		future := time.Now().UTC().Add(time.Hour)
		res, err := st.Forget(ctx, scope, domain.ForgetSelector{Before: &future}, false)
		if err != nil {
			t.Fatalf("forget before: %v", err)
		}
		if res.FactsClosed == 0 {
			t.Fatalf("forget before closed nothing: %+v", res)
		}
		hits, err := st.RecallFacts(ctx, scope, domain.Query{Text: "cutoff-" + run, Limit: 5})
		if err != nil {
			t.Fatalf("recall: %v", err)
		}
		if len(hits) != 0 {
			t.Fatalf("fact survived before forget: %+v", hits)
		}
	})

	t.Run("retention purge spares legal hold", func(t *testing.T) {
		st := open(t)
		scope := scopeFor("codex")
		sessionID := event.NewUUIDv7()
		appendSession(t, ctx, st, scope, sessionID, run)
		appendNotePrivacy(t, ctx, st, scope, sessionID, "purge "+run+" short lived", "short")
		appendNotePrivacy(t, ctx, st, scope, sessionID, "purge "+run+" under hold", "legal_hold")

		// Age 0 selects rows strictly older than "now". A fact created
		// in the same clock tick would not be due; let the clock move first.
		time.Sleep(10 * time.Millisecond)
		tenants, err := st.DueForPurge(ctx, 0, 100)
		if err != nil {
			t.Fatalf("due for purge: %v", err)
		}
		var due bool
		for _, id := range tenants {
			if id == scope.TenantID {
				due = true
			}
		}
		if !due {
			t.Fatalf("tenant %s is not due for purge: %v", scope.TenantID, tenants)
		}
		res, err := st.PurgeShortRetention(ctx, scope.TenantID, 1000, 0)
		if err != nil {
			t.Fatalf("purge: %v", err)
		}
		if res.Facts == 0 {
			t.Fatalf("purge redacted no facts: %+v", res)
		}
		hits, err := st.RecallFacts(ctx, scope, domain.Query{Text: "purge-" + run, Limit: 10, Any: true})
		if err != nil {
			t.Fatalf("recall: %v", err)
		}
		var held bool
		for _, h := range hits {
			if h.Statement == "[REDACTED]" {
				t.Fatal("a purged statement is still searchable")
			}
			held = true
		}
		if !held {
			t.Fatal("legal-hold fact was purged")
		}

		// The before selector must not sweep legal hold either.
		future := time.Now().UTC().Add(time.Hour)
		if _, err := st.Forget(ctx, scope, domain.ForgetSelector{Before: &future}, false); err != nil {
			t.Fatalf("forget before: %v", err)
		}
		hits, err = st.RecallFacts(ctx, scope, domain.Query{Text: "purge-" + run + " under hold", Limit: 10})
		if err != nil {
			t.Fatalf("recall after forget: %v", err)
		}
		if len(hits) == 0 {
			t.Fatal("forget before removed a legal-hold fact")
		}
	})
}

func appendNotePrivacy(t *testing.T, ctx context.Context, st Store, scope domain.Scope, sessionID, text, retention string) {
	t.Helper()
	ev := event.Event{
		SchemaVersion: 1,
		EventID:       event.NewUUIDv7(),
		TenantID:      scope.TenantID,
		UserID:        scope.UserID,
		AgentID:       scope.AgentID,
		SessionID:     sessionID,
		BranchID:      "00000000-0000-0000-0000-000000000000",
		Ts:            time.Now().UTC().Format(time.RFC3339Nano),
		Kind:          event.KindNote,
		Content:       &text,
		Note:          &event.Note{Tags: []string{"storetest"}},
		Privacy:       &event.Privacy{RetentionClass: retention},
		Provenance:    event.Provenance{Adapter: "storetest"},
	}
	if _, err := st.AppendEvents(ctx, scope, []event.Event{ev}, true); err != nil {
		t.Fatalf("append note: %v", err)
	}
}

func projectKey(run, suffix string) string {
	h := fmt.Sprintf("%016x", time.Now().UnixNano())
	return "prj_" + h[:15] + suffix
}

func appendSession(t *testing.T, ctx context.Context, st Store, scope domain.Scope, sessionID, run string) {
	t.Helper()
	start := event.Event{
		SchemaVersion: 1,
		EventID:       event.NewUUIDv7(),
		TenantID:      scope.TenantID,
		UserID:        scope.UserID,
		AgentID:       scope.AgentID,
		SessionID:     sessionID,
		BranchID:      "00000000-0000-0000-0000-000000000000",
		Ts:            time.Now().UTC().Format(time.RFC3339Nano),
		Kind:          event.KindSessionStart,
		Session:       &event.Session{Source: "startup"},
		Provenance:    event.Provenance{Adapter: "storetest", AdapterVersion: run},
	}
	if _, err := st.AppendEvents(ctx, scope, []event.Event{start}, true); err != nil {
		t.Fatalf("append session start: %v", err)
	}
}

func appendNote(t *testing.T, ctx context.Context, st Store, scope domain.Scope, sessionID, text string) {
	t.Helper()
	ev := event.Event{
		SchemaVersion: 1,
		EventID:       event.NewUUIDv7(),
		TenantID:      scope.TenantID,
		UserID:        scope.UserID,
		AgentID:       scope.AgentID,
		SessionID:     sessionID,
		BranchID:      "00000000-0000-0000-0000-000000000000",
		Ts:            time.Now().UTC().Format(time.RFC3339Nano),
		Kind:          event.KindNote,
		Content:       &text,
		Note:          &event.Note{Tags: []string{"storetest"}},
		Provenance:    event.Provenance{Adapter: "storetest"},
	}
	if _, err := st.AppendEvents(ctx, scope, []event.Event{ev}, true); err != nil {
		t.Fatalf("append note: %v", err)
	}
}

func decisionEvent(scope domain.Scope, sessionID, run, statement, scopeKey, confirmedBy string) event.Event {
	ev := event.Event{
		SchemaVersion: 1,
		EventID:       event.NewUUIDv7(),
		TenantID:      scope.TenantID,
		UserID:        scope.UserID,
		AgentID:       scope.AgentID,
		SessionID:     sessionID,
		BranchID:      "00000000-0000-0000-0000-000000000000",
		Ts:            time.Now().UTC().Format(time.RFC3339Nano),
		Kind:          event.KindDecision,
		Content:       &statement,
		Decision: &event.Decision{
			Status: "accepted", Rationale: "keeps rollback simple",
			Alternatives: []string{"rolling restart"}, Scope: "storage",
		},
		Provenance: event.Provenance{Adapter: "storetest"},
		Extra: map[string]json.RawMessage{
			"x-exp.scope_key":    json.RawMessage(quoteJSON(scopeKey)),
			"x-exp.confirmed_by": json.RawMessage(quoteJSON(confirmedBy)),
		},
	}
	ev.Provenance.AdapterVersion = run
	return ev
}

func quoteJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func strPtr(s string) *string { return &s }
