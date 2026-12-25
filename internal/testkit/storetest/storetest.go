// Package storetest is the contract suite every storage adapter must pass.
package storetest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
)

// Factory opens a migrated store for one test.
type Factory func(t *testing.T) Store

// Run exercises the invariants every backend must satisfy.
func Run(t *testing.T, open Factory) {
	t.Helper()
	ctx := context.Background()

	t.Run("append fixtures in order", func(t *testing.T) {
		st := open(t)
		scope := domain.Scope{
			TenantID: "00000000-0000-0000-0000-000000000001",
			UserID:   "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c02",
			AgentID:  "codex",
		}
		evs := Fixtures(t)
		receipt, err := st.AppendEvents(ctx, scope, evs, true)
		if err != nil {
			t.Fatalf("append: %v", err)
		}
		if len(receipt.Accepted) != len(evs) || len(receipt.Duplicates) != 0 {
			t.Fatalf("receipt = %+v", receipt)
		}
		for i, a := range receipt.Accepted {
			if a.Seq != int64(i) {
				t.Fatalf("accepted[%d].seq = %d, want %d", i, a.Seq, i)
			}
		}

		again, err := st.AppendEvents(ctx, scope, evs, true)
		if err != nil {
			t.Fatalf("append duplicate: %v", err)
		}
		if len(again.Accepted) != 0 || len(again.Duplicates) != len(evs) {
			t.Fatalf("duplicate receipt = %+v", again)
		}

		sess, err := st.GetSession(ctx, scope, evs[0].SessionID)
		if err != nil {
			t.Fatalf("get session: %v", err)
		}
		if sess.LastSeq != int64(len(evs)-1) {
			t.Fatalf("last_seq = %d", sess.LastSeq)
		}
	})

	t.Run("seq conflict", func(t *testing.T) {
		st := open(t)
		scope := scopeFor("codex")
		evs := Fixtures(t)
		if _, err := st.AppendEvents(ctx, scope, evs[:2], true); err != nil {
			t.Fatalf("seed: %v", err)
		}
		clash := evs[1]
		clash.EventID = event.NewUUIDv7()
		_, err := st.AppendEvents(ctx, scope, []event.Event{clash}, true)
		if err != domain.ErrSeqConflict {
			t.Fatalf("err = %v, want ErrSeqConflict", err)
		}
	})

	t.Run("unknown session", func(t *testing.T) {
		st := open(t)
		scope := scopeFor("codex")
		ev := Fixtures(t)[1]
		ev.EventID = event.NewUUIDv7()
		_, err := st.AppendEvents(ctx, scope, []event.Event{ev}, true)
		if err != domain.ErrUnknownSession {
			t.Fatalf("err = %v, want ErrUnknownSession", err)
		}
	})

	t.Run("note projects a fact", func(t *testing.T) {
		st := open(t)
		scope := scopeFor("codex")
		evs := Fixtures(t)
		if _, err := st.AppendEvents(ctx, scope, evs, true); err != nil {
			t.Fatalf("append: %v", err)
		}
		hits, err := st.RecallFacts(ctx, scope, domain.Query{Text: "PostgreSQL", Limit: 5})
		if err != nil {
			t.Fatalf("recall: %v", err)
		}
		if len(hits) == 0 {
			t.Fatal("expected a fact from the note fixture")
		}
	})

	t.Run("natural-language query falls back to OR", func(t *testing.T) {
		st := open(t)
		scope := scopeFor("codex")
		evs := Fixtures(t)
		if _, err := st.AppendEvents(ctx, scope, evs, true); err != nil {
			t.Fatalf("append: %v", err)
		}
		// "configured" and "search" are not in the note, so the AND query
		// cannot match; the OR query still finds it through "SQLite".
		q := domain.Query{Text: "How is SQLite configured for search?", Limit: 5}
		hits, err := st.RecallFacts(ctx, scope, q)
		if err != nil {
			t.Fatalf("recall all: %v", err)
		}
		if len(hits) != 0 {
			t.Fatalf("AND query matched %d facts, want 0", len(hits))
		}
		q.Any = true
		hits, err = st.RecallFacts(ctx, scope, q)
		if err != nil {
			t.Fatalf("recall any: %v", err)
		}
		if len(hits) == 0 {
			t.Fatal("OR query found no fact, want the note fact")
		}
	})

	t.Run("tenant isolation", func(t *testing.T) {
		st := open(t)
		a := scopeFor("codex")
		other := domain.Scope{
			TenantID: "00000000-0000-0000-0000-000000000002",
			UserID:   "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c99",
			AgentID:  "codex",
		}
		_ = other
		if _, err := st.AppendEvents(ctx, a, Fixtures(t), true); err != nil {
			t.Fatalf("append: %v", err)
		}
		// There is no seeded second tenant, so a foreign tenant must see an
		// error rather than rows.
		if _, _, err := st.Epochs(ctx, other); err == nil {
			t.Fatal("expected isolation error for unknown tenant")
		}
	})

	t.Run("session mismatch", func(t *testing.T) {
		st := open(t)
		scope := scopeFor("claude-code")
		evs := Fixtures(t)
		start := evs[0]
		if _, err := st.AppendEvents(ctx, scope, []event.Event{start}, true); err != nil {
			t.Fatalf("start: %v", err)
		}
		clone := start
		clone.EventID = event.NewUUIDv7()
		clone.SessionID = event.NewUUIDv7()
		_, err := st.AppendEvents(ctx, scope, []event.Event{clone}, true)
		if err != domain.ErrSessionMismatch {
			t.Fatalf("err = %v, want ErrSessionMismatch", err)
		}
	})

	t.Run("session belongs to its user", func(t *testing.T) {
		st := open(t)
		owner := scopeFor("claude-code")
		evs := Fixtures(t)
		if _, err := st.AppendEvents(ctx, owner, evs[:1], true); err != nil {
			t.Fatalf("start: %v", err)
		}
		intruder := owner
		intruder.UserID = "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c98"
		follow := evs[1]
		follow.UserID = intruder.UserID
		if _, err := st.AppendEvents(ctx, intruder, []event.Event{follow}, true); err == nil {
			t.Fatal("another user of the tenant appended to the session, want an error")
		}
		got, err := st.EventsBySession(ctx, owner, evs[0].SessionID)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if len(got) != 1 {
			t.Fatalf("session holds %d events, want only the owner's start event", len(got))
		}
	})

	t.Run("cross tenant reads nothing", func(t *testing.T) {
		st := open(t)
		a := scopeFor("claude-code")
		evs := Fixtures(t)
		if _, err := st.AppendEvents(ctx, a, evs, true); err != nil {
			t.Fatalf("append: %v", err)
		}
		b := domain.Scope{
			TenantID: "00000000-0000-0000-0000-000000000002",
			UserID:   "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c99",
			AgentID:  "claude-code",
		}
		got, err := st.EventsBySession(ctx, b, evs[0].SessionID)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("tenant B read %d events from A", len(got))
		}
	})

	t.Run("epochs bump on forget", func(t *testing.T) {
		st := open(t)
		scope := scopeFor("claude-code")
		evs := Fixtures(t)
		if _, err := st.AppendEvents(ctx, scope, evs, true); err != nil {
			t.Fatalf("append: %v", err)
		}
		cold, hot, err := st.Epochs(ctx, scope)
		if err != nil {
			t.Fatalf("epochs: %v", err)
		}
		hits, err := st.RecallFacts(ctx, scope, domain.Query{Text: "PostgreSQL", Limit: 5})
		if err != nil || len(hits) == 0 {
			t.Fatalf("recall: %v (%d hits)", err, len(hits))
		}
		res, err := st.Forget(ctx, scope, domain.ForgetSelector{FactIDs: []string{hits[0].ID}}, false)
		if err != nil || res.FactsClosed != 1 {
			t.Fatalf("forget = %+v,%v", res, err)
		}
		cold2, hot2, err := st.Epochs(ctx, scope)
		if err != nil {
			t.Fatalf("epochs: %v", err)
		}
		if cold2 != cold+1 {
			t.Fatalf("cold epoch = %d, want %d", cold2, cold+1)
		}
		if hot2 != hot+1 {
			t.Fatalf("hot epoch = %d, want %d", hot2, hot+1)
		}
	})

	t.Run("valid_at bounds recall and hides tombstones", func(t *testing.T) {
		st := open(t)
		scope := scopeFor("claude-code")
		if _, err := st.AppendEvents(ctx, scope, Fixtures(t), true); err != nil {
			t.Fatalf("append: %v", err)
		}
		past := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
		hits, err := st.RecallFacts(ctx, scope, domain.Query{Text: "PostgreSQL", Limit: 5, ValidAt: &past})
		if err != nil || len(hits) != 0 {
			t.Fatalf("valid_at before valid_from: %d hits, err %v", len(hits), err)
		}
		future := time.Now().Add(time.Hour)
		hits, err = st.RecallFacts(ctx, scope, domain.Query{Text: "PostgreSQL", Limit: 5, ValidAt: &future})
		if err != nil || len(hits) == 0 {
			t.Fatalf("valid_at after valid_from: %d hits, err %v", len(hits), err)
		}
		if hits[0].ValidTo != nil {
			t.Fatalf("open fact has valid_to %v", hits[0].ValidTo)
		}
		if _, err := st.Forget(ctx, scope, domain.ForgetSelector{FactIDs: []string{hits[0].ID}}, false); err != nil {
			t.Fatalf("forget: %v", err)
		}
		hits, err = st.RecallFacts(ctx, scope, domain.Query{Text: "PostgreSQL", Limit: 5, ValidAt: &future})
		if err != nil || len(hits) != 0 {
			t.Fatalf("tombstoned fact still recalled at valid_at: %d hits, err %v", len(hits), err)
		}
	})

	t.Run("idempotency keys", func(t *testing.T) {
		st := open(t)
		scope := scopeFor("codex")
		// Databases outlive a test run (PostgreSQL is shared), so keys must be unique per run.
		run := strconv.FormatInt(time.Now().UnixNano(), 36)
		k1, k2 := "k1-"+run, "k2-"+run
		rec := domain.IdempotencyRecord{RequestSHA256: []byte("hash-one-hash-one-hash-one-12345"), Status: 200, Body: []byte(`{"receipt_id":"r1"}`)}

		if _, found, err := st.LookupIdempotency(ctx, scope, "forget", k1); err != nil || found {
			t.Fatalf("before save: found=%v err=%v", found, err)
		}
		if err := st.SaveIdempotency(ctx, scope, "forget", k1, rec, time.Hour); err != nil {
			t.Fatalf("save: %v", err)
		}
		got, found, err := st.LookupIdempotency(ctx, scope, "forget", k1)
		if err != nil || !found {
			t.Fatalf("after save: found=%v err=%v", found, err)
		}
		if got.Status != 200 || string(got.RequestSHA256) != string(rec.RequestSHA256) || string(got.Body) != string(rec.Body) {
			t.Fatalf("stored record = %+v", got)
		}

		// First writer wins while the row is live.
		other := domain.IdempotencyRecord{RequestSHA256: []byte("hash-two"), Status: 201, Body: []byte(`{"receipt_id":"r2"}`)}
		if err := st.SaveIdempotency(ctx, scope, "forget", k1, other, time.Hour); err != nil {
			t.Fatalf("second save: %v", err)
		}
		if got, _, _ := st.LookupIdempotency(ctx, scope, "forget", k1); got.Status != 200 {
			t.Fatalf("a live key was overwritten: %+v", got)
		}

		// The key is scoped by endpoint and by tenant.
		if _, found, _ := st.LookupIdempotency(ctx, scope, "compact", k1); found {
			t.Fatal("key leaked across endpoints")
		}
		foreign := domain.Scope{TenantID: "00000000-0000-0000-0000-000000000002", UserID: scope.UserID, AgentID: scope.AgentID}
		if _, found, _ := st.LookupIdempotency(ctx, foreign, "forget", k1); found {
			t.Fatal("key leaked across tenants")
		}

		// An expired key is invisible and can be claimed again.
		if err := st.SaveIdempotency(ctx, scope, "forget", k2, rec, -time.Minute); err != nil {
			t.Fatalf("save expired: %v", err)
		}
		if _, found, _ := st.LookupIdempotency(ctx, scope, "forget", k2); found {
			t.Fatal("expired key still visible")
		}
		if err := st.SaveIdempotency(ctx, scope, "forget", k2, other, time.Hour); err != nil {
			t.Fatalf("re-save after expiry: %v", err)
		}
		if got, found, _ := st.LookupIdempotency(ctx, scope, "forget", k2); !found || got.Status != 201 {
			t.Fatalf("expired key not replaced: found=%v %+v", found, got)
		}
	})

	t.Run("redact keeps the row", func(t *testing.T) {
		st := open(t)
		scope := scopeFor("codex")
		evs := Fixtures(t)
		if _, err := st.AppendEvents(ctx, scope, evs, true); err != nil {
			t.Fatalf("append: %v", err)
		}
		before, err := st.EventsBySession(ctx, scope, evs[0].SessionID)
		if err != nil {
			t.Fatal(err)
		}
		res, err := st.Forget(ctx, scope, domain.ForgetSelector{EventIDs: []string{evs[1].EventID}}, false)
		if err != nil || res.Tombstones != 1 {
			t.Fatalf("forget = %+v,%v", res, err)
		}
		after, err := st.EventsBySession(ctx, scope, evs[0].SessionID)
		if err != nil || len(after) != len(before) {
			t.Fatalf("%d events after forget, want %d (%v)", len(after), len(before), err)
		}
	})

	t.Run("candidate dedupe key is idempotent", func(t *testing.T) {
		st := open(t)
		scope := scopeFor("codex")
		run := strconv.FormatInt(time.Now().UnixNano(), 36)
		in := domain.CandidateInput{
			Kind:           "fact",
			Payload:        []byte(`{"statement":"dedupe ` + run + ` lives"}`),
			Confidence:     0.8,
			DedupeKey:      "dedupe-" + run,
			PromptVersion:  "extract-v1",
			Model:          "stub",
			SourceEventIDs: []string{},
		}
		created, err := st.InsertCandidate(ctx, scope, in)
		if err != nil || !created {
			t.Fatalf("first insert = %v,%v", created, err)
		}
		// The same window seen twice writes one candidate, not two.
		created, err = st.InsertCandidate(ctx, scope, in)
		if err != nil || created {
			t.Fatalf("second insert = %v,%v", created, err)
		}
		pending, err := st.Candidates(ctx, scope, "pending", 500)
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		n := 0
		for _, c := range pending {
			if c.DedupeKey == in.DedupeKey {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("dedupe key stored %d times", n)
		}
	})

	t.Run("two workers never duplicate a candidate", func(t *testing.T) {
		st := open(t)
		scope := scopeFor("codex")
		run := strconv.FormatInt(time.Now().UnixNano(), 36)
		in := domain.CandidateInput{
			Kind:      "fact",
			Payload:   []byte(`{"statement":"race ` + run + `"}`),
			DedupeKey: "race-" + run,
		}
		const workers = 8
		var (
			wg      sync.WaitGroup
			mu      sync.Mutex
			created int
			failed  error
		)
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				ok, err := st.InsertCandidate(ctx, scope, in)
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					failed = err
					return
				}
				if ok {
					created++
				}
			}()
		}
		wg.Wait()
		if failed != nil {
			t.Fatalf("insert: %v", failed)
		}
		if created != 1 {
			t.Fatalf("%d workers created the same candidate, want 1", created)
		}
	})

	t.Run("accept closes the superseded fact", func(t *testing.T) {
		st := open(t)
		scope := scopeFor("codex")
		run := strings.ReplaceAll(strconv.FormatInt(time.Now().UnixNano(), 36), "-", "")
		old := "supersede" + run + " postgres"
		fresh := "supersede" + run + " sqlite"

		created, err := st.InsertCandidate(ctx, scope, domain.CandidateInput{
			Kind: "fact", Payload: []byte(`{"statement":"` + old + `"}`),
			DedupeKey: "sup-old-" + run, Confidence: 0.9,
		})
		if err != nil || !created {
			t.Fatalf("insert old = %v,%v", created, err)
		}
		pending, err := st.Candidates(ctx, scope, "pending", 500)
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		var oldID string
		for _, c := range pending {
			if c.DedupeKey == "sup-old-"+run {
				oldID = c.ID
			}
		}
		if oldID == "" {
			t.Fatal("candidate not found")
		}
		now := time.Now().UTC()
		oldRes, err := st.AcceptCandidate(ctx, scope, oldID, domain.FactInput{
			Statement: old, Kind: "fact", Subject: "project" + run, Predicate: "database",
			Object: "postgres", Confidence: 0.9, ValidFrom: now,
		})
		if err != nil {
			t.Fatalf("accept old: %v", err)
		}
		if oldRes.Outcome != domain.OutcomeInserted {
			t.Fatalf("outcome = %q, want inserted", oldRes.Outcome)
		}

		if _, err := st.InsertCandidate(ctx, scope, domain.CandidateInput{
			Kind: "fact", Payload: []byte(`{"statement":"` + fresh + `"}`),
			DedupeKey: "sup-new-" + run, Confidence: 0.9,
		}); err != nil {
			t.Fatalf("insert new: %v", err)
		}
		pending, err = st.Candidates(ctx, scope, "pending", 500)
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		var newID string
		for _, c := range pending {
			if c.DedupeKey == "sup-new-"+run {
				newID = c.ID
			}
		}
		res, err := st.AcceptCandidate(ctx, scope, newID, domain.FactInput{
			Statement: fresh, Kind: "fact", Subject: "project" + run, Predicate: "database",
			Object: "sqlite", Confidence: 0.9, ValidFrom: now.Add(time.Minute),
		})
		if err != nil {
			t.Fatalf("accept new: %v", err)
		}
		// The new fact is the current one and records what it replaced.
		if res.Outcome != domain.OutcomeSuperseded || res.SupersededID != oldRes.FactID {
			t.Fatalf("outcome = %q superseded_id = %q, want superseded %q",
				res.Outcome, res.SupersededID, oldRes.FactID)
		}

		// The old fact is closed: only the new statement answers now.
		hits, err := st.RecallFacts(ctx, scope, domain.Query{Text: "supersede" + run + " postgres", Limit: 5})
		if err != nil {
			t.Fatalf("recall old: %v", err)
		}
		if len(hits) != 0 {
			t.Fatalf("superseded fact still current: %d hits", len(hits))
		}
		hits, err = st.RecallFacts(ctx, scope, domain.Query{Text: "supersede" + run + " sqlite", Limit: 5})
		if err != nil || len(hits) != 1 {
			t.Fatalf("new fact recall = %d hits, err %v", len(hits), err)
		}
		// Accepting the same candidate again is a no-op, not a second fact.
		again, err := st.AcceptCandidate(ctx, scope, newID, domain.FactInput{
			Statement: fresh, Kind: "fact", Subject: "project" + run, Predicate: "database",
			Object: "sqlite", Confidence: 0.9, ValidFrom: now.Add(time.Minute),
		})
		if err != nil || again.Outcome != domain.OutcomeDuplicate {
			t.Fatalf("second accept = %q,%v want duplicate", again.Outcome, err)
		}
	})

	t.Run("forget blocks a pending candidate", func(t *testing.T) {
		st := open(t)
		scope := scopeFor("codex")
		run := strconv.FormatInt(time.Now().UnixNano(), 36)
		evs := Fixtures(t)
		if _, err := st.AppendEvents(ctx, scope, evs, true); err != nil {
			t.Fatalf("append: %v", err)
		}
		source := evs[1]
		if _, err := st.InsertCandidate(ctx, scope, domain.CandidateInput{
			Kind: "fact", Payload: []byte(`{"statement":"forgotten` + run + ` secret"}`),
			DedupeKey: "forget-" + run, SourceEventIDs: []string{source.EventID},
		}); err != nil {
			t.Fatalf("insert: %v", err)
		}
		// Forget lands while the candidate is still pending, exactly the window
		// an extraction worker can be holding.
		if _, err := st.Forget(ctx, scope, domain.ForgetSelector{EventIDs: []string{source.EventID}}, false); err != nil {
			t.Fatalf("forget: %v", err)
		}
		pending, err := st.Candidates(ctx, scope, "", 500)
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		for _, c := range pending {
			if c.DedupeKey != "forget-"+run {
				continue
			}
			if _, err := st.AcceptCandidate(ctx, scope, c.ID, domain.FactInput{
				Statement: "forgotten" + run + " secret", Kind: "fact", ValidFrom: time.Now().UTC(),
			}); err == nil {
				t.Fatal("accept resurrected a forgotten candidate")
			} else if !errors.Is(err, domain.ErrForgottenSource) && !errors.Is(err, domain.ErrNotFound) {
				t.Fatalf("accept error = %v", err)
			}
		}
		hits, err := st.RecallFacts(ctx, scope, domain.Query{Text: "forgotten" + run, Limit: 5})
		if err != nil {
			t.Fatalf("recall: %v", err)
		}
		if len(hits) != 0 {
			t.Fatalf("forgotten candidate produced %d facts", len(hits))
		}
	})

	t.Run("budget refuses overspend", func(t *testing.T) {
		st := open(t)
		scope := scopeFor("codex")
		run := strconv.FormatInt(time.Now().UnixNano(), 36)
		capability := "extract-" + run
		day := time.Now().UTC()

		ok, err := st.TakeBudget(ctx, scope, capability, day, 40, 100)
		if err != nil || !ok {
			t.Fatalf("first charge = %v,%v", ok, err)
		}
		ok, err = st.TakeBudget(ctx, scope, capability, day, 70, 100)
		if err != nil || ok {
			t.Fatalf("overspend allowed = %v,%v", ok, err)
		}
		used, err := st.BudgetUsed(ctx, scope, capability, day)
		if err != nil || used != 40 {
			t.Fatalf("used = %d,%v want 40", used, err)
		}

		// Concurrent charges cannot both see room under the limit.
		concurrent := "extract-race-" + run
		var (
			wg      sync.WaitGroup
			mu      sync.Mutex
			granted int
		)
		for i := 0; i < 20; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				ok, err := st.TakeBudget(ctx, scope, concurrent, day, 10, 100)
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					t.Errorf("charge: %v", err)
					return
				}
				if ok {
					granted++
				}
			}()
		}
		wg.Wait()
		if granted != 10 {
			t.Fatalf("%d charges granted under a 100 token budget, want 10", granted)
		}
		if used, err := st.BudgetUsed(ctx, scope, concurrent, day); err != nil || used != 100 {
			t.Fatalf("race budget used = %d,%v want 100", used, err)
		}
	})

	t.Run("jobs are leased once", func(t *testing.T) {
		st := open(t)
		scope := scopeFor("codex")
		id, err := st.EnqueueJob(ctx, scope, domain.JobInput{Kind: "extract", Trigger: "manual"})
		if err != nil {
			t.Fatalf("enqueue: %v", err)
		}
		// A job with no window covers the whole session.
		job, err := st.Job(ctx, scope, id)
		if err != nil {
			t.Fatalf("job: %v", err)
		}
		if !job.WindowStart.IsZero() || !job.WindowEnd.IsZero() {
			t.Fatalf("window = %v..%v, want open", job.WindowStart, job.WindowEnd)
		}

		seen := 0
		claimed := domain.JobClaim{}
		for i := 0; i < 5 && seen == 0; i++ {
			claims, err := st.ClaimJobs(ctx, "storetest", "extract", 4, time.Minute)
			if err != nil {
				t.Fatalf("claim: %v", err)
			}
			for _, c := range claims {
				if c.JobID == id {
					seen++
					claimed = c
				}
			}
		}
		if seen != 1 {
			t.Fatalf("job claimed %d times", seen)
		}
		if claimed.TenantID != scope.TenantID || claimed.UserID != scope.UserID {
			t.Fatalf("claim = %+v", claimed)
		}
		// The lease keeps a second claimer out.
		claims, err := st.ClaimJobs(ctx, "other", "extract", 10, time.Minute)
		if err != nil {
			t.Fatalf("second claim: %v", err)
		}
		for _, c := range claims {
			if c.JobID == id {
				t.Fatal("a leased job was claimed twice")
			}
		}
		jobScope := domain.Scope{TenantID: claimed.TenantID, UserID: claimed.UserID, AgentID: scope.AgentID}
		// A worker that lost its lease must not overwrite the one that has it.
		if err := st.FinishJob(ctx, jobScope, id, "other", "failed", nil, "late"); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("finish without the lease = %v, want ErrNotFound", err)
		}
		if err := st.RetryJob(ctx, jobScope, id, "other", time.Now(), nil, "late"); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("retry without the lease = %v, want ErrNotFound", err)
		}
		if err := st.FinishJob(ctx, jobScope, id, "storetest", "done", map[string]any{"turns": 1}, ""); err != nil {
			t.Fatalf("finish: %v", err)
		}
		claims, err = st.ClaimJobs(ctx, "third", "extract", 10, time.Minute)
		if err != nil {
			t.Fatalf("third claim: %v", err)
		}
		for _, c := range claims {
			if c.JobID == id {
				t.Fatal("a finished job was leased again")
			}
		}
	})

	t.Run("memory model", func(t *testing.T) {
		RunMemoryModel(t, open)
	})

	t.Run("registry", func(t *testing.T) {
		RunRegistry(t, open)
	})

	t.Run("memory lifecycle", func(t *testing.T) {
		RunMemoryLifecycle(t, open)
	})

	t.Run("entity graph", func(t *testing.T) {
		RunEntityGraph(t, open)
	})
}

func scopeFor(agent string) domain.Scope {
	return domain.Scope{
		TenantID: "00000000-0000-0000-0000-000000000001",
		UserID:   "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c02",
		AgentID:  agent,
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return raw
}

// sortEvents orders by seq; events without a seq sort last by timestamp.
func sortEvents(evs []event.Event) {
	sort.SliceStable(evs, func(i, j int) bool {
		a, b := evs[i].Seq, evs[j].Seq
		if a == nil || b == nil {
			return a != nil
		}
		if *a != *b {
			return *a < *b
		}
		return evs[i].Ts < evs[j].Ts
	})
}

// Fixtures loads the golden events ordered by seq.
func Fixtures(t *testing.T) []event.Event {
	t.Helper()
	dir := fixtureDir(t)
	paths, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("fixtures in %s: %v", dir, err)
	}
	var evs []event.Event
	var sessionID string
	for _, p := range paths {
		raw := readFile(t, p)
		ev, err := event.Parse(raw, event.Options{Replay: true})
		if err != nil {
			t.Fatalf("parse %s: %v", p, err)
		}
		if ev.Kind == event.KindSessionStart {
			sessionID = ev.SessionID
		}
		evs = append(evs, *ev)
	}
	// The ordered run is the Claude Code session started by the session_start
	// fixture. Other fixtures exercise standalone shapes (a Codex artifact
	// turn and an error tool result) and are not part of this chain.
	var chain []event.Event
	for _, ev := range evs {
		if ev.SessionID != sessionID {
			continue
		}
		if ev.Kind == event.KindToolResult && ev.Seq != nil && *ev.Seq == 0 {
			continue
		}
		chain = append(chain, ev)
	}
	sortEvents(chain)
	return chain
}

// fixtureDir walks up from the test working directory to api/fixtures.
func fixtureDir(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		candidate := filepath.Join(dir, "api", "fixtures")
		if st, err := os.Stat(candidate); err == nil && st.IsDir() {
			return candidate
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	t.Fatal("api/fixtures not found above the test directory")
	return ""
}
