package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/httpserver"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/adapter/stats"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// The synthetic corpus mirrors docs/testing.md §11. Every ceiling below is a
// test assertion, not a log line: a breach fails the suite.
const (
	perfTurns             = 10000
	perfFacts             = 2000
	perfEntities          = 200
	perfSkills            = 50
	perfProcedures        = 50
	perfConcurrentRecalls = 50
	perfCompactEvents     = 1000

	ingestBatchCeiling   = 200 * time.Millisecond
	recallP95Ceiling     = 100 * time.Millisecond
	concurrentP95Ceiling = 150 * time.Millisecond
	compactCeiling       = 2 * time.Second
	rssCeilingBytes      = 200 << 20
)

// TestPerfRecall seeds a P0-sized corpus (10k events, 2k facts, 200 entities,
// 50 skills, 50 procedures) and asserts the §11 ceilings. Run with
// -short to skip; the nightly workflow runs the full suite.
func TestPerfRecall(t *testing.T) {
	if testing.Short() {
		t.Skip("perf test skipped in -short mode")
	}
	ctx := context.Background()
	path := testpg.DSN(t)
	st, err := postgres.Open(ctx, path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	a, err := auth.Embedded(ctx, st, "local", "local")
	if err != nil {
		t.Fatalf("auth: %v", err)
	}
	cfg := config.Config{AuthMode: config.ModeEmbedded, DBURL: path, DataDir: t.TempDir(), MaxBodyBytes: 8 << 20}
	h := newHarness(t, cfg, st, a, "")
	s := newSession(auth.SeedTenantID, auth.SeedUserID, "claude-code")
	if status, r := h.postEvents(startEvent(s, "startup")); status != 200 {
		t.Fatalf("start: %d %+v", status, r)
	}

	ingestLatency(t, h, s)

	// P0 has no write API for the registries, so the fixture is inserted
	// directly; recall does not read these tables yet, they only count towards
	// the profile ceilings checked by onemem doctor.
	if err := seedRegistries(ctx, t, path, perfEntities, perfSkills, perfProcedures); err != nil {
		t.Fatalf("seed registries: %v", err)
	}

	snapshot, err := stats.Postgres(ctx, path, "local")
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	t.Logf("corpus: %d events, %d facts, %d sessions, %.1f MiB",
		snapshot.Events, snapshot.Facts, snapshot.Sessions, float64(snapshot.DBSizeBytes)/(1<<20))
	if snapshot.Events < perfTurns+perfFacts {
		t.Errorf("events = %d, want >= %d", snapshot.Events, perfTurns+perfFacts)
	}
	if snapshot.Facts < perfFacts {
		t.Errorf("facts = %d, want >= %d", snapshot.Facts, perfFacts)
	}
	if got := countRows(t, path, "entities"); got < perfEntities {
		t.Errorf("entities = %d, want >= %d", got, perfEntities)
	}
	if got := countRows(t, path, "skills"); got < perfSkills {
		t.Errorf("skills = %d, want >= %d", got, perfSkills)
	}
	if got := countRows(t, path, "procedures"); got < perfProcedures {
		t.Errorf("procedures = %d, want >= %d", got, perfProcedures)
	}

	sequentialRecallLatency(t, h)
	concurrentRecallLatency(t, h)
	compactLatency(t, h)

	if rss := residentSetSize(t); rss > rssCeilingBytes {
		t.Errorf("resident memory %.1f MiB > %d MiB ceiling", float64(rss)/(1<<20), rssCeilingBytes>>20)
	} else {
		t.Logf("resident memory: %.1f MiB (ceiling %d MiB)", float64(rss)/(1<<20), rssCeilingBytes>>20)
	}
}

func ingestLatency(t *testing.T, h *harness, s session) {
	t.Helper()
	var ingest time.Duration
	batches := 0
	post := func(batch []event.Event, what string, offset int) {
		t.Helper()
		start := time.Now()
		status, r := h.postEvents(batch...)
		if status != 200 {
			t.Fatalf("%s %d: %d %+v", what, offset, status, r)
		}
		ingest += time.Since(start)
		batches++
	}
	for i := 0; i < perfTurns; i += 100 {
		batch := make([]event.Event, 0, 100)
		for j := i; j < i+100 && j < perfTurns; j++ {
			batch = append(batch, turnEvent(s, event.RoleUser, fmt.Sprintf("conversation history number %d about OneMem", j)))
		}
		post(batch, "turns", i)
	}
	for i := 0; i < perfFacts; i += 100 {
		batch := make([]event.Event, 0, 100)
		for j := i; j < i+100 && j < perfFacts; j++ {
			batch = append(batch, noteEvent(s, fmt.Sprintf("Event number %d: PostgreSQL and pgvector are the storage choice.", j)))
		}
		post(batch, "notes", i)
	}
	avg := ingest / time.Duration(batches)
	t.Logf("ingest: %d batches, avg %v per 100 events", batches, avg)
	if avg > ingestBatchCeiling {
		t.Errorf("ingest batch avg %v > %v", avg, ingestBatchCeiling)
	}
}

func sequentialRecallLatency(t *testing.T, h *harness) {
	t.Helper()
	var samples []time.Duration
	for i := 0; i < 50; i++ {
		start := time.Now()
		status, rec := h.recall("PostgreSQL")
		if status != 200 {
			t.Fatalf("recall: %d", status)
		}
		if len(rec.Items) == 0 {
			t.Fatalf("recall returned no items")
		}
		samples = append(samples, time.Since(start))
	}
	sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
	p50 := samples[len(samples)/2]
	p95 := samples[(len(samples)*95)/100]
	t.Logf("recall sequential: p50=%v p95=%v n=50", p50, p95)
	if p95 > recallP95Ceiling {
		t.Errorf("recall p95 %v > %v", p95, recallP95Ceiling)
	}
}

func concurrentRecallLatency(t *testing.T, h *harness) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"query": "PostgreSQL", "budget_tokens": 4000, "include_context": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		status int
		took   time.Duration
		err    error
	}
	results := make(chan result, perfConcurrentRecalls)
	var wg sync.WaitGroup
	start := make(chan struct{})
	started := time.Now()
	for i := 0; i < perfConcurrentRecalls; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			t0 := time.Now()
			req, err := http.NewRequest(http.MethodPost, h.srv.URL+"/v1/recall", bytes.NewReader(payload))
			if err != nil {
				results <- result{err: err}
				return
			}
			req.Header.Set("Content-Type", "application/json")
			resp, err := h.srv.Client().Do(req)
			if err != nil {
				results <- result{err: err}
				return
			}
			_, _ = resp.Body.Read(make([]byte, 1))
			resp.Body.Close()
			results <- result{status: resp.StatusCode, took: time.Since(t0)}
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	wall := time.Since(started)

	var samples []time.Duration
	for r := range results {
		if r.err != nil {
			t.Fatalf("concurrent recall: %v", r.err)
		}
		if r.status != http.StatusOK {
			t.Fatalf("concurrent recall status %d", r.status)
		}
		samples = append(samples, r.took)
	}
	if len(samples) != perfConcurrentRecalls {
		t.Fatalf("concurrent recalls = %d, want %d", len(samples), perfConcurrentRecalls)
	}
	sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
	p95 := samples[(len(samples)*95)/100]
	t.Logf("recall concurrent: n=%d p95=%v wall=%v", len(samples), p95, wall)
	if p95 > concurrentP95Ceiling {
		t.Errorf("concurrent recall p95 %v > %v", p95, concurrentP95Ceiling)
	}
}

func compactLatency(t *testing.T, h *harness) {
	t.Helper()
	s := newSession(auth.SeedTenantID, auth.SeedUserID, "claude-code")
	if status, r := h.postEvents(startEvent(s, "startup")); status != 200 {
		t.Fatalf("compact session start: %d %+v", status, r)
	}
	for i := 0; i < perfCompactEvents; i += 100 {
		batch := make([]event.Event, 0, 100)
		for j := i; j < i+100 && j < perfCompactEvents; j++ {
			role := event.RoleUser
			if j%2 == 1 {
				role = event.RoleAssistant
			}
			batch = append(batch, turnEvent(s, role, fmt.Sprintf("Compact turn %d: the release checklist covers build, vet and test.", j)))
		}
		if status, r := h.postEvents(batch...); status != 200 {
			t.Fatalf("compact turns %d: %d %+v", i, status, r)
		}
	}
	start := time.Now()
	status, body := h.do(http.MethodPost, "/v1/compact", map[string]any{
		"session_id": s.id, "target_tokens": 1024,
	})
	took := time.Since(start)
	t.Logf("compact: %d events in %v", perfCompactEvents, took)
	if status != http.StatusOK {
		t.Fatalf("compact: %d %s", status, body)
	}
	if took > compactCeiling {
		t.Errorf("compact %v > %v for %d events", took, compactCeiling, perfCompactEvents)
	}
}

// seedRegistries fills the entity, skill and procedure tables that P0 has no
// HTTP writer for.
func seedRegistries(ctx context.Context, t *testing.T, path string, entities, skills, procedures int) error {
	db := testpg.SQL(t, path)
	db.SetMaxOpenConns(1)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for i := 0; i < entities; i++ {
		if _, err := db.ExecContext(ctx, `INSERT INTO entities
			(id, tenant_id, user_id, name, entity_type, aliases, created_at, updated_at)
			VALUES ($1, $2, $3, $4, 'thing', '{}', $5, $6)`,
			uuid.NewString(), auth.SeedTenantID, auth.SeedUserID,
			fmt.Sprintf("Entity %03d", i), now, now); err != nil {
			return fmt.Errorf("entity %d: %w", i, err)
		}
	}
	for i := 0; i < skills; i++ {
		if _, err := db.ExecContext(ctx, `INSERT INTO skills
			(id, tenant_id, user_id, name, version, description, when_to_use, content, tags, status, source_event_ids, created_at, updated_at)
			VALUES ($1, $2, $3, $4, 1, $5, $6, $7, '{}', 'active', '{}', $8, $9)`,
			uuid.NewString(), auth.SeedTenantID, auth.SeedUserID,
			fmt.Sprintf("Skill %03d", i), "Run the release checklist.", "Use when a release is prepared.", "Run the release checklist.", now, now); err != nil {
			return fmt.Errorf("skill %d: %w", i, err)
		}
	}
	steps := `["build","vet","test"]`
	for i := 0; i < procedures; i++ {
		if _, err := db.ExecContext(ctx, `INSERT INTO procedures
			(id, tenant_id, user_id, name, version, goal, steps, preconditions, success_criteria, status, source_event_ids, created_at, updated_at)
			VALUES ($1, $2, $3, $4, 1, $5, $6, '[]', '[]', 'active', '{}', $7, $8)`,
			uuid.NewString(), auth.SeedTenantID, auth.SeedUserID,
			fmt.Sprintf("Procedure %03d", i), "Ship a release.", steps, now, now); err != nil {
			return fmt.Errorf("procedure %d: %w", i, err)
		}
	}
	return nil
}

func countRows(t *testing.T, path, table string) int {
	t.Helper()
	db := testpg.SQL(t, path)
	var n int
	if err := db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// residentSetSize reads the OS-reported working set of the test process.
func residentSetSize(t *testing.T) uint64 {
	t.Helper()
	switch runtime.GOOS {
	case "windows":
		script := fmt.Sprintf("(Get-Process -Id %d).WorkingSet64", os.Getpid())
		out, err := exec.Command("powershell", "-NoProfile", "-Command", script).Output()
		if err != nil {
			t.Fatalf("rss: %v", err)
		}
		value, err := strconv.ParseUint(strings.TrimSpace(string(out)), 10, 64)
		if err != nil {
			t.Fatalf("rss %q: %v", strings.TrimSpace(string(out)), err)
		}
		return value
	case "linux":
		raw, err := os.ReadFile("/proc/self/statm")
		if err != nil {
			t.Fatalf("rss: %v", err)
		}
		fields := strings.Fields(string(raw))
		pages, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			t.Fatalf("rss: %v", err)
		}
		return pages * uint64(os.Getpagesize())
	default:
		out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(os.Getpid())).Output()
		if err != nil {
			t.Fatalf("rss: %v", err)
		}
		kb, err := strconv.ParseUint(strings.TrimSpace(string(out)), 10, 64)
		if err != nil {
			t.Fatalf("rss: %v", err)
		}
		return kb * 1024
	}
}

// BenchmarkRecall measures the HTTP recall path against a 2k-fact corpus so
// `go test -bench . -cpuprofile` can attribute time inside the handler.
func BenchmarkRecall(b *testing.B) {
	ctx := context.Background()
	path := testpg.DSN(b)
	st, err := postgres.Open(ctx, path)
	if err != nil {
		b.Fatalf("open: %v", err)
	}
	defer st.Close()
	a, err := auth.Embedded(ctx, st, "local", "local")
	if err != nil {
		b.Fatalf("auth: %v", err)
	}
	pol := policy.Default()
	pol.Retrieval.TopK = 10
	pv, err := policy.Version(pol)
	if err != nil {
		b.Fatalf("policy version: %v", err)
	}
	cfg := config.Config{AuthMode: config.ModeEmbedded, DBURL: path, DataDir: b.TempDir(), MaxBodyBytes: 8 << 20}
	srv := httptest.NewServer(httpserver.New(cfg, st, pol, pv, a, "bench").Handler())
	defer srv.Close()

	scope := domain.Scope{TenantID: auth.SeedTenantID, UserID: auth.SeedUserID, AgentID: "claude-code"}
	seed := make([]event.Event, 0, perfFacts+1)
	now := time.Now().UTC()
	// A note needs an open session of its own user, so the seed starts one.
	seed = append(seed, event.Event{
		SchemaVersion: 1,
		EventID:       "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b0001",
		TenantID:      auth.SeedTenantID,
		UserID:        auth.SeedUserID,
		AgentID:       "claude-code",
		SessionID:     "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c99",
		Ts:            now.Add(-time.Second).Format(time.RFC3339Nano),
		Kind:          event.KindSessionStart,
		Session:       &event.Session{Source: "startup"},
		Provenance:    event.Provenance{Adapter: "memeval/bench", AdapterVersion: "1"},
	})
	for i := 0; i < perfFacts; i++ {
		content := fmt.Sprintf("Benchmark fact %d: PostgreSQL and pgvector back the storage layer.", i)
		seed = append(seed, event.Event{
			SchemaVersion: 1,
			EventID:       fmt.Sprintf("bench-%06d", i),
			TenantID:      auth.SeedTenantID,
			UserID:        auth.SeedUserID,
			AgentID:       "claude-code",
			SessionID:     "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c99",
			Ts:            now.Add(time.Duration(i) * time.Millisecond).Format(time.RFC3339Nano),
			Kind:          event.KindNote,
			Content:       &content,
			Note:          &event.Note{Tags: []string{"bench"}},
			Provenance:    event.Provenance{Adapter: "memeval/bench", AdapterVersion: "1"},
		})
	}
	for i := 0; i < len(seed); i += 100 {
		end := i + 100
		if end > len(seed) {
			end = len(seed)
		}
		if _, err := st.AppendEvents(ctx, scope, seed[i:end], false); err != nil {
			b.Fatalf("seed: %v", err)
		}
	}

	payload := []byte(`{"query":"PostgreSQL storage","budget_tokens":4000,"include_context":true,"top_k":10}`)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		resp, err := srv.Client().Post(srv.URL+"/v1/recall", "application/json", bytes.NewReader(payload))
		if err != nil {
			b.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(resp.Body)
			b.Fatalf("status %d: %s", resp.StatusCode, body)
		}
		resp.Body.Close()
	}
}
