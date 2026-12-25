package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"hash/fnv"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/audit"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/domain/fts"
	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/usecase/embedding"
)

// RunMemoryLifecycle exercises what happens to memory after it is written:
// registry embeddings, forget and retention reaching episodes, the extraction
// queue's follow-ups and retries, project scope isolation, and confidence
// decay.
func RunMemoryLifecycle(t *testing.T, open Factory) {
	t.Helper()
	ctx := context.Background()

	t.Run("registry rows are embedded by one worker pass", func(t *testing.T) {
		st := open(t)
		scope := scopeFor("claude-code")
		meta, err := st.IndexMeta(ctx)
		if err != nil {
			t.Fatalf("index meta: %v", err)
		}
		emb := termEmbedder{dim: meta.Dim, model: meta.Model}

		sk, err := st.PutSkill(ctx, scope, domain.SkillInput{
			Name: "rotate-credential", Description: "Rotate a leaked credential.",
			WhenToUse: "when a credential leaks", Content: "run the rotation script",
		})
		if err != nil {
			t.Fatalf("put skill: %v", err)
		}
		if _, err := st.PromoteSkill(ctx, scope, sk.ID); err != nil {
			t.Fatalf("promote skill: %v", err)
		}
		proc, err := st.PutProcedure(ctx, scope, domain.ProcedureInput{
			Name: "drain-and-restart", Goal: "Drain a worker and restart it.",
			Steps: []string{"drain the queue", "restart the worker"},
		})
		if err != nil {
			t.Fatalf("put procedure: %v", err)
		}
		old, err := st.PutSkill(ctx, scope, domain.SkillInput{
			Name: "retired-skill", Description: "Never embedded once retired.", Content: "noop",
		})
		if err != nil {
			t.Fatalf("put retired skill: %v", err)
		}
		if _, err := st.DeprecateSkill(ctx, scope, old.ID); err != nil {
			t.Fatalf("deprecate: %v", err)
		}

		pending, err := st.PendingRegistryEmbeddings(ctx, 100)
		if err != nil {
			t.Fatalf("pending: %v", err)
		}
		if !hasWork(pending, domain.RegistryKindSkill, sk.ID) || !hasWork(pending, domain.RegistryKindProcedure, proc.ID) {
			t.Fatalf("pending = %+v, want the skill and the procedure", pending)
		}
		if hasWork(pending, domain.RegistryKindSkill, old.ID) {
			t.Fatal("a deprecated skill was queued for embedding")
		}

		// Before the worker runs, a vector search still finds the rows lexically.
		qvec := emb.vector("leaked credential")
		hits, err := st.SearchSkills(ctx, scope, domain.RegistryQuery{Statuses: []string{domain.RegistryActive}}, "leaked credential", qvec)
		if err != nil {
			t.Fatalf("search pending skill: %v", err)
		}
		if len(hits) == 0 || hits[0].Skill.ID != sk.ID {
			t.Fatalf("pending skill dropped from a vector search: %+v", hits)
		}

		res, err := embedding.NewRegistry(st, emb, 64).Backfill(ctx)
		if err != nil {
			t.Fatalf("backfill: %v", err)
		}
		if res.Embedded < 2 {
			t.Fatalf("embedded = %d, want >= 2", res.Embedded)
		}
		pending, err = st.PendingRegistryEmbeddings(ctx, 100)
		if err != nil {
			t.Fatalf("pending after: %v", err)
		}
		if hasWork(pending, domain.RegistryKindSkill, sk.ID) || hasWork(pending, domain.RegistryKindProcedure, proc.ID) {
			t.Fatalf("rows still pending after a pass: %+v", pending)
		}
		read, err := st.SkillByID(ctx, scope, sk.ID)
		if err != nil || read.EmbeddingModel != meta.Model {
			t.Fatalf("skill embedding model = %q, %v; want %q", read.EmbeddingModel, err, meta.Model)
		}

		hits, err = st.SearchSkills(ctx, scope, domain.RegistryQuery{Statuses: []string{domain.RegistryActive}}, "leaked credential", qvec)
		if err != nil || len(hits) == 0 || hits[0].Skill.ID != sk.ID {
			t.Fatalf("embedded skill not retrievable: %+v, %v", hits, err)
		}
		phits, err := st.SearchProcedures(ctx, scope, domain.RegistryQuery{}, "restart the worker", emb.vector("restart the worker"))
		if err != nil || len(phits) == 0 || phits[0].Procedure.ID != proc.ID {
			t.Fatalf("embedded procedure not retrievable: %+v, %v", phits, err)
		}

		// The write is guarded: no second vector, no vector for a retired row.
		if err := st.SetSkillEmbedding(ctx, scope, sk.ID, meta.Model, qvec); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("re-embedding an embedded skill = %v, want ErrNotFound", err)
		}
		if err := st.SetSkillEmbedding(ctx, scope, old.ID, meta.Model, qvec); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("embedding a deprecated skill = %v, want ErrNotFound", err)
		}
		if err := st.SetProcedureEmbedding(ctx, scope, proc.ID, meta.Model, nil); err == nil {
			t.Fatal("an empty vector was accepted")
		}
	})

	t.Run("forget and retention remove episodes", func(t *testing.T) {
		st := open(t)
		scope := scopeFor("claude-code")
		sessA, sessB := event.NewUUIDv7(), event.NewUUIDv7()
		appendSession(t, ctx, st, scope, sessA, "lifecycle")
		appendSession(t, ctx, st, scope, sessB, "lifecycle")
		noteA := appendLifecycleNote(t, ctx, st, scope, sessA, "episode source alpha", "", "")
		noteB := appendLifecycleNote(t, ctx, st, scope, sessB, "episode source beta", "", "")
		putEpisode(t, ctx, st, scope, sessA, noteA.EventID, "alpha goal")
		putEpisode(t, ctx, st, scope, sessB, noteB.EventID, "beta goal")

		res, err := st.Forget(ctx, scope, domain.ForgetSelector{EventIDs: []string{noteA.EventID}}, false)
		if err != nil {
			t.Fatalf("forget events: %v", err)
		}
		if res.Derived < 1 {
			t.Fatalf("forget derived = %d, want the episode counted", res.Derived)
		}
		if eps := listEpisodes(t, ctx, st, scope, sessA); len(eps) != 0 {
			t.Fatalf("episode citing a forgotten event survived: %+v", eps)
		}
		if eps := listEpisodes(t, ctx, st, scope, sessB); len(eps) != 1 {
			t.Fatalf("an unrelated episode was removed: %+v", eps)
		}
		if chain, ok := st.(interface {
			AuditChain(context.Context, string) ([]audit.Row, error)
		}); ok {
			rows, err := chain.AuditChain(ctx, scope.TenantID)
			if err != nil {
				t.Fatalf("audit chain: %v", err)
			}
			if !hasAudit(rows, "memory.forget", res.ReceiptID) {
				t.Fatalf("forget wrote no memory.forget audit row for receipt %s", res.ReceiptID)
			}
		}

		if _, err := st.Forget(ctx, scope, domain.ForgetSelector{SessionID: sessB}, false); err != nil {
			t.Fatalf("forget session: %v", err)
		}
		if eps := listEpisodes(t, ctx, st, scope, sessB); len(eps) != 0 {
			t.Fatalf("episode of a forgotten session survived: %+v", eps)
		}

		sessC := event.NewUUIDv7()
		appendSession(t, ctx, st, scope, sessC, "lifecycle")
		short := appendLifecycleNote(t, ctx, st, scope, sessC, "short lived episode text", "short", "")
		putEpisode(t, ctx, st, scope, sessC, short.EventID, "short goal")
		// A negative age puts the cutoff in the future, so the event just written
		// is already past it regardless of clock skew between test and database.
		purge, err := st.PurgeShortRetention(ctx, scope.TenantID, 100, -time.Hour)
		if err != nil {
			t.Fatalf("purge: %v", err)
		}
		if purge.Episodes != 1 {
			t.Fatalf("purge episodes = %d, want 1", purge.Episodes)
		}
		if eps := listEpisodes(t, ctx, st, scope, sessC); len(eps) != 0 {
			t.Fatalf("episode citing a purged event survived: %+v", eps)
		}
	})

	t.Run("candidates refuse forgotten sources", func(t *testing.T) {
		st := open(t)
		scope := scopeFor("codex")
		sess := event.NewUUIDv7()
		appendSession(t, ctx, st, scope, sess, "lifecycle")
		note := appendLifecycleNote(t, ctx, st, scope, sess, "candidate source gamma", "", "")
		if _, err := st.Forget(ctx, scope, domain.ForgetSelector{EventIDs: []string{note.EventID}}, false); err != nil {
			t.Fatalf("forget: %v", err)
		}
		for name, sources := range map[string][]string{
			"redacted": {note.EventID},
			"missing":  {event.NewUUIDv7()},
		} {
			_, err := st.InsertCandidate(ctx, scope, domain.CandidateInput{
				SessionID: sess, Kind: "fact", Payload: []byte(`{"statement":"gamma"}`),
				DedupeKey: "forgotten-" + name, Confidence: 0.9, SourceEventIDs: sources,
			})
			if !errors.Is(err, domain.ErrForgottenSource) {
				t.Fatalf("%s source: err = %v, want ErrForgottenSource", name, err)
			}
		}
		pending, err := st.Candidates(ctx, scope, "pending", 100)
		if err != nil {
			t.Fatalf("candidates: %v", err)
		}
		for _, c := range pending {
			if strings.HasPrefix(c.DedupeKey, "forgotten-") {
				t.Fatalf("a candidate with a forgotten source was stored: %+v", c)
			}
		}
	})

	t.Run("extraction queue keeps mid-job turns", func(t *testing.T) {
		st := open(t)
		scope := scopeFor("codex")
		sess := event.NewUUIDv7()
		appendSession(t, ctx, st, scope, sess, "lifecycle")
		t0 := time.Now().UTC().Truncate(time.Millisecond)

		first, err := st.EnqueueJob(ctx, scope, domain.JobInput{Kind: "extract", Trigger: "turn", SessionID: sess, WindowStart: t0, WindowEnd: t0})
		if err != nil {
			t.Fatalf("enqueue: %v", err)
		}
		again, err := st.EnqueueJob(ctx, scope, domain.JobInput{Kind: "extract", Trigger: "turn", SessionID: sess, WindowStart: t0.Add(time.Second), WindowEnd: t0.Add(time.Second)})
		if err != nil || again != first {
			t.Fatalf("re-enqueue = %q, %v; want the queued job %q widened", again, err, first)
		}
		job, err := st.Job(ctx, scope, first)
		if err != nil {
			t.Fatalf("job: %v", err)
		}
		if !job.WindowStart.Equal(t0) || !job.WindowEnd.Equal(t0.Add(time.Second)) {
			t.Fatalf("window = %v..%v, want %v..%v", job.WindowStart, job.WindowEnd, t0, t0.Add(time.Second))
		}

		if !claimJob(t, ctx, st, first, time.Minute) {
			t.Fatal("queued job was not claimed")
		}
		// A turn that lands while the job runs is parked, not lost.
		if _, err := st.EnqueueJob(ctx, scope, domain.JobInput{Kind: "extract", Trigger: "turn", SessionID: sess, WindowStart: t0.Add(2 * time.Second), WindowEnd: t0.Add(2 * time.Second)}); err != nil {
			t.Fatalf("enqueue mid-job: %v", err)
		}
		if err := st.FinishJob(ctx, scope, first, "storetest", "done", nil, ""); err != nil {
			t.Fatalf("finish: %v", err)
		}
		claims, err := st.ClaimJobs(ctx, "storetest", "extract", 10, time.Minute)
		if err != nil {
			t.Fatalf("claim follow-up: %v", err)
		}
		var follow domain.Job
		for _, c := range claims {
			j, err := st.Job(ctx, scope, c.JobID)
			if err == nil && j.SessionID == sess && c.JobID != first {
				follow = j
			}
		}
		if follow.ID == "" {
			t.Fatal("the mid-job turn produced no follow-up job")
		}
		if !follow.WindowStart.Equal(t0.Add(2*time.Second)) || !follow.WindowEnd.Equal(t0.Add(2*time.Second)) {
			t.Fatalf("follow-up window = %v..%v", follow.WindowStart, follow.WindowEnd)
		}

		// A failed job is retried after its backoff, not before.
		if err := st.RetryJob(ctx, scope, follow.ID, "storetest", time.Now().Add(time.Hour), map[string]any{"turns": 1}, "model timeout"); err != nil {
			t.Fatalf("retry: %v", err)
		}
		if err := st.RetryJob(ctx, scope, follow.ID, "storetest", time.Now(), nil, "again"); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("retrying a queued job = %v, want ErrNotFound", err)
		}
		if claimJob(t, ctx, st, follow.ID, time.Minute) {
			t.Fatal("a job was claimed before its backoff elapsed")
		}
		retried, err := st.Job(ctx, scope, follow.ID)
		if err != nil || retried.Status != "queued" || retried.Error != "model timeout" {
			t.Fatalf("retried job = %+v, %v", retried, err)
		}
	})

	t.Run("a job that keeps losing its lease fails at the attempts cap", func(t *testing.T) {
		st := open(t)
		scope := scopeFor("codex")
		sess := event.NewUUIDv7()
		appendSession(t, ctx, st, scope, sess, "lifecycle")
		id, err := st.EnqueueJob(ctx, scope, domain.JobInput{Kind: "extract", Trigger: "turn", SessionID: sess})
		if err != nil {
			t.Fatalf("enqueue: %v", err)
		}
		for attempt := 1; attempt <= domain.MaxJobAttempts; attempt++ {
			// The lease ends by the clock of the database, which a virtual machine may
			// set back while the test sleeps, so wait for the claim and not for a time.
			deadline := time.Now().Add(15 * time.Second)
			for !claimJob(t, ctx, st, id, time.Second) {
				if time.Now().After(deadline) {
					t.Fatalf("attempt %d: job not claimed", attempt)
				}
				time.Sleep(250 * time.Millisecond)
			}
		}
		var job domain.Job
		for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(250 * time.Millisecond) {
			if claimJob(t, ctx, st, id, time.Second) {
				t.Fatal("a job was leased past the attempts cap")
			}
			if job, err = st.Job(ctx, scope, id); err != nil || job.Status == "failed" || time.Now().After(deadline) {
				break
			}
		}
		if err != nil || job.Status != "failed" || job.Attempts != domain.MaxJobAttempts {
			t.Fatalf("exhausted job = %+v, %v; want failed after %d attempts", job, err, domain.MaxJobAttempts)
		}
	})

	t.Run("project facts stay in their project", func(t *testing.T) {
		st := open(t)
		base := scopeFor("claude-code")
		sess := event.NewUUIDv7()
		appendSession(t, ctx, st, base, sess, "lifecycle")
		keyA, keyB := projectKey("a", "a"), projectKey("b", "b")
		if keyA == keyB {
			keyB = keyB[:len(keyB)-1] + "c"
		}
		appendLifecycleNote(t, ctx, st, base, sess, "scopeprobe alpha builds with make", "", keyA)
		appendLifecycleNote(t, ctx, st, base, sess, "scopeprobe beta builds with bazel", "", keyB)
		appendLifecycleNote(t, ctx, st, base, sess, "scopeprobe user prefers tabs", "", "")
		appendLifecycleNote(t, ctx, st, base, sess, "scopeprobe malformed key stays user", "", "prj_NOTHEX")

		// A candidate accepted from a project turn is a project fact too.
		src := appendLifecycleNote(t, ctx, st, base, sess, "raw turn for the candidate", "", keyA)
		if _, err := st.InsertCandidate(ctx, base, domain.CandidateInput{
			SessionID: sess, Kind: "fact", Payload: []byte(`{"statement":"scopeprobe alpha deploys on friday"}`),
			DedupeKey: "scope-cand", Confidence: 0.9, SourceEventIDs: []string{src.EventID},
		}); err != nil {
			t.Fatalf("insert candidate: %v", err)
		}
		cands, err := st.Candidates(ctx, base, "pending", 100)
		if err != nil {
			t.Fatalf("candidates: %v", err)
		}
		for _, c := range cands {
			if c.DedupeKey != "scope-cand" {
				continue
			}
			if _, err := st.AcceptCandidate(ctx, base, c.ID, domain.FactInput{
				Statement: "scopeprobe alpha deploys on friday", Kind: "fact", Confidence: 0.9,
			}); err != nil {
				t.Fatalf("accept: %v", err)
			}
		}

		recall := func(key string) map[string]bool {
			s := base
			s.ScopeKey = key
			hits, err := st.RecallFacts(ctx, s, domain.Query{Text: "scopeprobe", Limit: 50})
			if err != nil {
				t.Fatalf("recall: %v", err)
			}
			got := map[string]bool{}
			for _, h := range hits {
				got[h.Statement] = true
			}
			return got
		}
		inA, inB, none := recall(keyA), recall(keyB), recall("")
		for _, want := range []string{"scopeprobe alpha builds with make", "scopeprobe alpha deploys on friday",
			"scopeprobe user prefers tabs", "scopeprobe malformed key stays user"} {
			if !inA[want] {
				t.Errorf("project A recall misses %q: %v", want, inA)
			}
		}
		if inA["scopeprobe beta builds with bazel"] {
			t.Error("project A sees project B's fact")
		}
		if !inB["scopeprobe beta builds with bazel"] || inB["scopeprobe alpha builds with make"] ||
			inB["scopeprobe alpha deploys on friday"] {
			t.Errorf("project B recall = %v", inB)
		}
		if !inB["scopeprobe user prefers tabs"] || !none["scopeprobe user prefers tabs"] {
			t.Error("a user-scope fact is not visible everywhere")
		}
		if none["scopeprobe alpha builds with make"] || none["scopeprobe beta builds with bazel"] {
			t.Errorf("a request without a key sees project facts: %v", none)
		}
	})

	t.Run("confidence decays with a floor", func(t *testing.T) {
		st := open(t)
		scope := scopeFor("codex")
		sess := event.NewUUIDv7()
		appendSession(t, ctx, st, scope, sess, "lifecycle")
		appendLifecycleNote(t, ctx, st, scope, sess, "decayprobe the cache is warm", "", "")
		before := factConfidence(t, ctx, st, scope, "decayprobe the cache is warm")
		_, hotBefore, err := st.Epochs(ctx, scope)
		if err != nil {
			t.Fatalf("epochs: %v", err)
		}

		halfLife := 180 * 24 * time.Hour
		d := domain.FactDecay{Now: time.Now().UTC().Add(halfLife), HalfLife: halfLife, Floor: 0.2, MinStep: 24 * time.Hour}
		n, err := st.DecayFacts(ctx, scope, d, 0)
		if err != nil || n != 1 {
			t.Fatalf("decay = %d, %v; want 1", n, err)
		}
		after := factConfidence(t, ctx, st, scope, "decayprobe the cache is warm")
		if want := before / 2; math.Abs(after-want) > 0.01 {
			t.Fatalf("confidence after one half-life = %.4f, want about %.4f", after, want)
		}
		if _, hotAfter, _ := st.Epochs(ctx, scope); hotAfter <= hotBefore {
			t.Fatal("decay did not bump the hot epoch")
		}

		// Within MinStep of the last step nothing changes.
		if n, err := st.DecayFacts(ctx, scope, d, 0); err != nil || n != 0 {
			t.Fatalf("second decay at the same instant = %d, %v; want 0", n, err)
		}
		// Far later the confidence stops at the floor.
		d.Now = d.Now.Add(10 * halfLife)
		if _, err := st.DecayFacts(ctx, scope, d, 0); err != nil {
			t.Fatalf("decay to floor: %v", err)
		}
		if got := factConfidence(t, ctx, st, scope, "decayprobe the cache is warm"); math.Abs(got-0.2) > 1e-6 {
			t.Fatalf("confidence = %.6f, want the 0.2 floor", got)
		}
		d.Now = d.Now.Add(10 * halfLife)
		if n, err := st.DecayFacts(ctx, scope, d, 0); err != nil || n != 0 {
			t.Fatalf("decay below the floor = %d, %v; want 0", n, err)
		}
	})
}

// termEmbedder is a deterministic bag-of-words embedder for contract tests:
// texts sharing terms get similar vectors. It stands in for a model only here.
type termEmbedder struct {
	dim   int
	model string
}

func (e termEmbedder) Model() string { return e.model }
func (e termEmbedder) Dim() int      { return e.dim }

func (e termEmbedder) Embed(_ context.Context, _ llm.Kind, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		out[i] = e.vector(t)
	}
	return out, nil
}

func (e termEmbedder) vector(text string) []float32 {
	v := make([]float32, e.dim)
	for _, term := range fts.Terms(text) {
		h := fnv.New32a()
		_, _ = h.Write([]byte(strings.ToLower(term)))
		v[int(h.Sum32()%uint32(e.dim))]++
	}
	var norm float64
	for _, x := range v {
		norm += float64(x * x)
	}
	if norm == 0 {
		v[0] = 1
		return v
	}
	for i := range v {
		v[i] = float32(float64(v[i]) / math.Sqrt(norm))
	}
	return v
}

func hasWork(items []domain.RegistryWorkItem, kind, id string) bool {
	for _, it := range items {
		if it.Kind == kind && it.ID == id {
			return true
		}
	}
	return false
}

func hasAudit(rows []audit.Row, action, targetID string) bool {
	for _, r := range rows {
		if r.Action == action && r.TargetID == targetID {
			return true
		}
	}
	return false
}

// appendLifecycleNote appends one note and returns it. retention sets the
// privacy class; scopeKey, when set, is sent as x-exp.scope_key.
func appendLifecycleNote(t *testing.T, ctx context.Context, st Store, scope domain.Scope, sessionID, text, retention, scopeKey string) event.Event {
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
	if retention != "" {
		ev.Privacy = &event.Privacy{RetentionClass: retention}
	}
	if scopeKey != "" {
		ev.Extra = map[string]json.RawMessage{"x-exp.scope_key": json.RawMessage(quoteJSON(scopeKey))}
	}
	if _, err := st.AppendEvents(ctx, scope, []event.Event{ev}, true); err != nil {
		t.Fatalf("append note: %v", err)
	}
	return ev
}

func putEpisode(t *testing.T, ctx context.Context, st Store, scope domain.Scope, sessionID, eventID, goal string) {
	t.Helper()
	started := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	ep := domain.EpisodeInput{
		ID: event.NewUUIDv7(), AgentID: scope.AgentID, SessionID: sessionID, Goal: goal,
		Actions: []string{"tool_call: probe"}, Outcome: "done", EventIDs: []string{eventID},
		StartedAt: started, EndedAt: started.Add(time.Second),
	}
	if n, err := st.ReplaceEpisodes(ctx, scope, sessionID, []domain.EpisodeInput{ep}); err != nil || n != 1 {
		t.Fatalf("replace episodes = %d, %v", n, err)
	}
}

func listEpisodes(t *testing.T, ctx context.Context, st Store, scope domain.Scope, sessionID string) []domain.Episode {
	t.Helper()
	eps, err := st.ListEpisodes(ctx, scope, domain.EpisodeQuery{SessionID: sessionID})
	if err != nil {
		t.Fatalf("list episodes: %v", err)
	}
	return eps
}

// claimJob claims until id shows up or the queue returns nothing new.
func claimJob(t *testing.T, ctx context.Context, st Store, id string, lease time.Duration) bool {
	t.Helper()
	for i := 0; i < 5; i++ {
		claims, err := st.ClaimJobs(ctx, "storetest", "extract", 10, lease)
		if err != nil {
			t.Fatalf("claim: %v", err)
		}
		for _, c := range claims {
			if c.JobID == id {
				return true
			}
		}
		if len(claims) == 0 {
			return false
		}
	}
	return false
}

func factConfidence(t *testing.T, ctx context.Context, st Store, scope domain.Scope, statement string) float64 {
	t.Helper()
	facts, err := st.ListFacts(ctx, scope)
	if err != nil {
		t.Fatalf("list facts: %v", err)
	}
	for _, f := range facts {
		if f.Statement == statement {
			return f.Confidence
		}
	}
	t.Fatalf("fact %q not found", statement)
	return 0
}
