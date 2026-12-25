package httpserver

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/usecase/memory"
)

// compactionJobTimeout bounds one background compaction. The summary call has
// its own deadline; this is the outer stop for a job that never returns.
const compactionJobTimeout = 2 * time.Minute

// compactionJobRetention keeps a finished job pollable for a while so a client
// that saw 202 can read the result after a short delay.
const compactionJobRetention = 15 * time.Minute

// maxCompactionJobs bounds the jobs that wait or run, so a caller cannot grow
// the queue without limit.
const maxCompactionJobs = 256

// compactionJobStatus is the lifecycle of one background compaction.
type compactionJobStatus string

const (
	compactionRunning compactionJobStatus = "running"
	compactionDone    compactionJobStatus = "done"
	compactionFailed  compactionJobStatus = "failed"
)

// compactionJob is the observable state of one background hub compaction. The
// job is process-local: a restart drops in-flight work, which is safe because
// compaction is idempotent and the caller can simply request it again.
type compactionJob struct {
	ID            string
	TenantID      string
	UserID        string
	SessionID     string
	Target        int
	Status        compactionJobStatus
	Generation    int
	Tokens        int
	Strategy      string
	Model         string
	PromptVersion string
	Degraded      []string
	Error         string
	CreatedAt     time.Time
}

// compactionJobs runs hub-mode LLM compactions off the request path. The
// synchronous /v1/compact path only ever summarizes with the heuristic; a
// model-backed summary is accepted with 202 and finished here, so a slow or
// expensive provider call never holds a client request open.
type compactionJobs struct {
	sem chan struct{}

	mu   sync.Mutex
	jobs map[string]*compactionJob
	wg   sync.WaitGroup
}

func newCompactionJobs(concurrency int) *compactionJobs {
	if concurrency < 1 {
		concurrency = 1
	}
	return &compactionJobs{
		sem:  make(chan struct{}, concurrency),
		jobs: make(map[string]*compactionJob),
	}
}

// Submit starts one background compaction and returns its job id immediately.
// The same request while its job still runs gets that job: a client that lost
// the 202 and retries does not compact twice. ok is false when the queue is full.
func (q *compactionJobs) Submit(st memory.CompactionStore, scope domain.Scope, sessionID string, target int, summ memory.Summarizer) (id string, ok bool) {
	q.mu.Lock()
	q.pruneLocked(time.Now())
	running := 0
	for _, job := range q.jobs {
		if job.Status != compactionRunning {
			continue
		}
		running++
		if job.ownedBy(scope) && job.SessionID == sessionID && job.Target == target {
			q.mu.Unlock()
			return job.ID, true
		}
	}
	if running >= maxCompactionJobs {
		q.mu.Unlock()
		return "", false
	}
	id = "cmp_" + uuid.NewString()
	q.jobs[id] = &compactionJob{
		ID:        id,
		TenantID:  scope.TenantID,
		UserID:    scope.UserID,
		SessionID: sessionID,
		Target:    target,
		Status:    compactionRunning,
		CreatedAt: time.Now(),
	}
	q.wg.Add(1)
	q.mu.Unlock()

	go func() {
		defer q.wg.Done()
		q.sem <- struct{}{}
		defer func() { <-q.sem }()

		ctx, cancel := context.WithTimeout(context.Background(), compactionJobTimeout)
		defer cancel()
		res, err := memory.CompactWith(ctx, st, scope, sessionID, target, summ)

		q.mu.Lock()
		defer q.mu.Unlock()
		job := q.jobs[id]
		if job == nil {
			return
		}
		if err != nil {
			job.Status = compactionFailed
			job.Error = compactionProblem(err)
			slog.Warn("background compaction failed", "session", sessionID, "err", err)
			return
		}
		job.Status = compactionDone
		job.Generation = res.Generation
		job.Tokens = res.Tokens
		job.Strategy = res.Strategy
		job.Model = res.Model
		job.PromptVersion = res.PromptVersion
		job.Degraded = res.Degraded
	}()
	return id, true
}

// compactionProblem is what the caller may read about a failed job. The cause is
// in the log: a store or provider error can name internals.
func compactionProblem(err error) string {
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return "session not found"
	case errors.Is(err, context.DeadlineExceeded):
		return "the compaction timed out"
	default:
		return "could not compact the session"
	}
}

func (j *compactionJob) ownedBy(scope domain.Scope) bool {
	return j.TenantID == scope.TenantID && j.UserID == scope.UserID
}

// Get returns a copy of one job, or false when the id is unknown, pruned or
// another user's.
func (q *compactionJobs) Get(scope domain.Scope, id string) (compactionJob, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pruneLocked(time.Now())
	job, ok := q.jobs[id]
	if !ok || !job.ownedBy(scope) {
		return compactionJob{}, false
	}
	return *job, true
}

// pruneLocked drops finished jobs older than the retention window. Running
// jobs are never pruned.
func (q *compactionJobs) pruneLocked(now time.Time) {
	for id, job := range q.jobs {
		if job.Status != compactionRunning && now.Sub(job.CreatedAt) > compactionJobRetention {
			delete(q.jobs, id)
		}
	}
}

// Wait blocks until every submitted job finished or ctx ends.
func (q *compactionJobs) Wait(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		q.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
