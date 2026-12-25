package consolidate

import (
	"context"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/testkit/storetest"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
	"github.com/huu-quyet/onemem/internal/usecase/extract"
)

func openStore(t *testing.T) *postgres.Store {
	t.Helper()
	ctx := context.Background()
	path := testpg.DSN(t)
	st, err := postgres.Open(ctx, path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func seed(t *testing.T, st *postgres.Store, scope domain.Scope) string {
	t.Helper()
	evs := storetest.Fixtures(t)
	// The fixture session holds nothing the heuristics extract on their own: its
	// note is already a fact and its decision belongs to the register.
	turn, text := evs[0], "Remember that the staging port is 9443"
	turn.EventID, turn.Kind, turn.Role = event.NewUUIDv7(), event.KindTurn, event.RoleUser
	turn.Content, turn.Session, turn.Seq = &text, nil, nil
	evs = append(evs, turn)
	if _, err := st.AppendEvents(context.Background(), scope, evs, true); err != nil {
		t.Fatalf("append: %v", err)
	}
	return evs[0].SessionID
}

func workerScope() domain.Scope {
	return domain.Scope{
		TenantID: "00000000-0000-0000-0000-000000000001",
		UserID:   "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c02",
		AgentID:  "codex",
	}
}

func enqueue(t *testing.T, st *postgres.Store, scope domain.Scope, session string) string {
	t.Helper()
	id, err := st.EnqueueJob(context.Background(), scope, domain.JobInput{
		Kind: "extract", Trigger: "manual", SessionID: session,
	})
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	return id
}

// pendingCount counts candidates for this user in the given status.
func pendingCount(t *testing.T, st *postgres.Store, scope domain.Scope, status string) []domain.Candidate {
	t.Helper()
	cands, err := st.Candidates(context.Background(), scope, status, 200)
	if err != nil {
		t.Fatalf("candidates: %v", err)
	}
	return cands
}

func TestWorkerHoldsCandidatesForReview(t *testing.T) {
	st := openStore(t)
	scope := workerScope()
	session := seed(t, st, scope)
	jobID := enqueue(t, st, scope, session)

	// The note in the fixture already projects one fact at append time, so the
	// guard is that the worker adds nothing on top of it.
	before, err := st.RecallFacts(context.Background(), scope, domain.Query{Text: "SQLite", Limit: 10})
	if err != nil {
		t.Fatalf("recall: %v", err)
	}

	// Heuristic-only extractor: the worker must run without a model profile.
	w := New(st, extract.New(extract.Config{}), Config{Owner: "test", Batch: 4})
	n, err := w.Step(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("step = %d,%v", n, err)
	}

	job, err := st.Job(context.Background(), scope, jobID)
	if err != nil {
		t.Fatalf("job: %v", err)
	}
	if job.Status != "done" {
		t.Fatalf("job status = %q", job.Status)
	}
	pending := pendingCount(t, st, scope, "pending")
	if len(pending) == 0 {
		t.Fatal("no candidates were written")
	}
	// Default rules review instead of promoting: no fact may exist yet.
	accepted := pendingCount(t, st, scope, "accepted")
	if len(accepted) != 0 {
		t.Fatalf("%d candidates were auto-accepted", len(accepted))
	}
	after, err := st.RecallFacts(context.Background(), scope, domain.Query{Text: "SQLite", Limit: 10})
	if err != nil {
		t.Fatalf("recall: %v", err)
	}
	if len(after) != len(before) {
		t.Fatalf("recall grew from %d to %d facts without approval", len(before), len(after))
	}
	for _, c := range pending {
		if c.DedupeKey == "" {
			t.Fatalf("candidate %s has no dedupe key", c.ID)
		}
		if c.PromptVersion == "" {
			t.Fatalf("candidate %s has no prompt version", c.ID)
		}
	}
}

func TestWorkerRunsTwiceWithoutDuplicating(t *testing.T) {
	st := openStore(t)
	scope := workerScope()
	session := seed(t, st, scope)
	ctx := context.Background()
	enqueue(t, st, scope, session)

	w := New(st, extract.New(extract.Config{}), Config{
		Owner: "test", Batch: 4,
		Rules: Rules{AutoAccept: true, MinConfidence: 0.5},
	})
	if _, err := w.Step(ctx); err != nil {
		t.Fatalf("first step: %v", err)
	}
	first := pendingCount(t, st, scope, "")
	if len(first) == 0 {
		t.Fatal("first run wrote no candidates")
	}
	hotAfterFirst, _, err := st.Epochs(ctx, scope)
	if err != nil {
		t.Fatalf("epochs: %v", err)
	}

	// A second window over the same session must converge, not duplicate.
	enqueue(t, st, scope, session)
	if _, err := w.Step(ctx); err != nil {
		t.Fatalf("second step: %v", err)
	}
	second := pendingCount(t, st, scope, "")
	if len(second) != len(first) {
		t.Fatalf("candidates %d -> %d after a re-run", len(first), len(second))
	}

	// Accepting the same candidate twice leaves one fact.
	accepted := pendingCount(t, st, scope, "accepted")
	if len(accepted) == 0 {
		t.Fatal("auto-accept produced no accepted candidate")
	}
	res, err := Accept(ctx, st, scope, accepted[0])
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	if res.Outcome != domain.OutcomeDuplicate {
		t.Fatalf("second accept outcome = %q, want duplicate", res.Outcome)
	}
	if hot, _, err := st.Epochs(ctx, scope); err != nil {
		t.Fatalf("epochs: %v", err)
	} else if hot < hotAfterFirst {
		t.Fatalf("epoch_cold moved backwards: %d -> %d", hotAfterFirst, hot)
	}
}

func TestWorkerForgetDuringWindowDoesNotResurrect(t *testing.T) {
	st := openStore(t)
	scope := workerScope()
	ctx := context.Background()
	evs := storetest.Fixtures(t)
	if _, err := st.AppendEvents(ctx, scope, evs, true); err != nil {
		t.Fatalf("append: %v", err)
	}
	session := evs[0].SessionID
	jobID := enqueue(t, st, scope, session)

	// Forget lands between the enqueue and the worker's read of the window.
	var noteID string
	for _, ev := range evs {
		if ev.Kind == "note" {
			noteID = ev.EventID
			break
		}
	}
	if noteID == "" {
		t.Fatal("fixture has no note event")
	}
	if _, err := st.Forget(ctx, scope, domain.ForgetSelector{EventIDs: []string{noteID}}, false); err != nil {
		t.Fatalf("forget: %v", err)
	}

	w := New(st, extract.New(extract.Config{}), Config{Owner: "test", Batch: 4})
	if _, err := w.Step(ctx); err != nil {
		t.Fatalf("step: %v", err)
	}
	job, err := st.Job(ctx, scope, jobID)
	if err != nil {
		t.Fatalf("job: %v", err)
	}
	if job.Status != "done" {
		t.Fatalf("job status = %q error = %q", job.Status, job.Error)
	}
	for _, c := range pendingCount(t, st, scope, "") {
		if len(c.SourceEventIDs) == 1 && c.SourceEventIDs[0] == noteID {
			t.Fatalf("candidate %s cites the forgotten event", c.ID)
		}
	}
	hits, err := st.RecallFacts(ctx, scope, domain.Query{Text: "SQLite", Limit: 10})
	if err != nil {
		t.Fatalf("recall: %v", err)
	}
	for _, h := range hits {
		if contains(h.SourceEventIDs, noteID) {
			t.Fatalf("fact %s resurrected the forgotten event", h.ID)
		}
	}
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func TestRulesDecide(t *testing.T) {
	base := domain.Candidate{
		Kind:           "fact",
		DedupeKey:      "abc",
		SourceEventIDs: []string{"ev-1"},
		Confidence:     0.95,
	}
	cases := []struct {
		name   string
		rules  Rules
		mutate func(*domain.Candidate)
		want   string
		reason string
	}{
		{"review by default", DefaultRules(), nil, ActionHold, "auto_accept_disabled"},
		{"no source events", Rules{AutoAccept: true}, func(c *domain.Candidate) {
			c.SourceEventIDs = nil
		}, ActionReject, "no_source_events"},
		{"no dedupe key", Rules{AutoAccept: true}, func(c *domain.Candidate) {
			c.DedupeKey = ""
		}, ActionReject, "no_dedupe_key"},
		{"below threshold", Rules{AutoAccept: true, MinConfidence: 0.9}, func(c *domain.Candidate) {
			c.Confidence = 0.5
		}, ActionHold, "below_auto_accept_threshold"},
		{"kind excluded", Rules{AutoAccept: true, MinConfidence: 0.5, Kinds: []string{"decision"}},
			nil, ActionHold, "kind_not_auto_accepted"},
		{"accepted", Rules{AutoAccept: true, MinConfidence: 0.5}, nil, ActionAccept, "auto_accept"},
	}
	for _, tc := range cases {
		cand := base
		if tc.mutate != nil {
			tc.mutate(&cand)
		}
		action, reason := tc.rules.Decide(cand)
		if action != tc.want || reason != tc.reason {
			t.Fatalf("%s: %s/%s, want %s/%s", tc.name, action, reason, tc.want, tc.reason)
		}
	}
}

func TestFactMapsCandidateKinds(t *testing.T) {
	cases := map[string]string{"fact": "fact", "profile": "preference", "decision": "event"}
	for kind, want := range cases {
		got, ok := FactKind(kind)
		if !ok || got != want {
			t.Fatalf("FactKind(%q) = %q,%v want %q", kind, got, ok, want)
		}
	}
	if _, ok := FactKind("procedure"); ok {
		t.Fatal("procedure is not a fact kind")
	}

	payload, err := EncodePayload(extract.Candidate{
		Kind: "fact", Statement: " the queue is kafka ", Subject: "infra",
		Predicate: "queue", Object: "kafka", Tier: extract.TierRegex,
	})
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	cand := domain.Candidate{
		Kind: "fact", Payload: payload, Confidence: 0.8,
		SourceEventIDs: []string{"ev-1"}, PromptVersion: extract.PromptVersion, Model: "stub",
	}
	in, err := Fact(cand)
	if err != nil {
		t.Fatalf("fact: %v", err)
	}
	if in.Statement != "the queue is kafka" || in.Kind != "fact" {
		t.Fatalf("fact input = %+v", in)
	}
	if in.Subject != "infra" || in.Predicate != "queue" || in.Object != "kafka" {
		t.Fatalf("triple = %q/%q/%q", in.Subject, in.Predicate, in.Object)
	}
	if in.PromptVersion != extract.PromptVersion || in.Model != "stub" {
		t.Fatalf("provenance lost: %+v", in)
	}

	if _, err := Fact(domain.Candidate{Kind: "fact", Payload: []byte(`{}`)}); err == nil {
		t.Fatal("a payload without a statement must not become a fact")
	}
}

// A turn sent through POST /v1/memories starts and ends its own window. The
// database rounds the event's time and truncates the window's.
func TestWindowKeepsATurnRoundedPastItsEnd(t *testing.T) {
	st := openStore(t)
	scope := workerScope()
	ctx := context.Background()
	evs := storetest.Fixtures(t)
	at := time.Date(2026, 12, 22, 14, 20, 28, 873_690_900, time.UTC)
	turn, text := evs[0], "Remember that the staging port is 9443"
	turn.EventID, turn.Kind, turn.Role = event.NewUUIDv7(), event.KindTurn, event.RoleUser
	turn.Content, turn.Session, turn.Seq, turn.Ts = &text, nil, nil, at.Format(time.RFC3339Nano)
	if _, err := st.AppendEvents(ctx, scope, append(evs, turn), true); err != nil {
		t.Fatal(err)
	}
	id, err := st.EnqueueJob(ctx, scope, domain.JobInput{Kind: "extract", Trigger: "turn", SessionID: turn.SessionID, WindowStart: at, WindowEnd: at})
	if err != nil {
		t.Fatal(err)
	}
	job, err := st.Job(ctx, scope, id)
	if err != nil {
		t.Fatal(err)
	}
	// The floor equals the confidence of the regex tier: equal is enough.
	stats, err := New(st, extract.New(extract.Config{}), Config{Rules: Rules{AutoAccept: true, MinConfidence: 0.7}}).Extract(ctx, scope, job)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Turns != 1 || stats.Accepted != 1 {
		t.Fatalf("stats = %+v, want the turn read and its candidate accepted", stats)
	}
}
