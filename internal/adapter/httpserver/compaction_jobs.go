package httpserver

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/usecase/memory"
)

// compactionJobTimeout bounds one background compaction. The summary call has
// its own deadline; this is the outer stop for a job that never returns.
const compactionJobTimeout = 2 * time.Minute

// compactionJobRetention keeps a finished job pollable for a while so a client
// that saw 202 can read the result after a short delay.
const compactionJobRetention = 15 * time.Minute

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
	SessionID     string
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
func (q *compactionJobs) Submit(id string, st memory.CompactionStore, scope domain.Scope, sessionID string, target int, summ memory.Summarizer) {
	q.mu.Lock()
	q.pruneLocked(time.Now())
	q.jobs[id] = &compactionJob{
		ID:        id,
		SessionID: sessionID,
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
			job.Error = err.Error()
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
}

// Get returns a copy of one job, or false when the id is unknown or pruned.
func (q *compactionJobs) Get(id string) (compactionJob, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pruneLocked(time.Now())
	job, ok := q.jobs[id]
	if !ok {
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
