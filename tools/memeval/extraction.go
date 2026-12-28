package main

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/usecase/consolidate"
	"github.com/huu-quyet/onemem/internal/usecase/extract"
)

// extractionStats sums the consolidation job outcomes of one run. They are
// counts only; candidate text never reaches a report.
type extractionStats struct {
	Jobs       int            `json:"jobs"`
	JobsFailed int            `json:"jobs_failed"`
	Turns      int            `json:"turns"`
	Candidates int            `json:"candidates"`
	Created    int            `json:"created"`
	Accepted   int            `json:"accepted"`
	Held       int            `json:"held"`
	Rejected   int            `json:"rejected"`
	Tiers      map[string]int `json:"tiers,omitempty"`
	Degraded   map[string]int `json:"degraded,omitempty"`
}

func (s *extractionStats) add(o extractionStats) {
	s.Jobs += o.Jobs
	s.JobsFailed += o.JobsFailed
	s.Turns += o.Turns
	s.Candidates += o.Candidates
	s.Created += o.Created
	s.Accepted += o.Accepted
	s.Held += o.Held
	s.Rejected += o.Rejected
	for k, v := range o.Tiers {
		if s.Tiers == nil {
			s.Tiers = map[string]int{}
		}
		s.Tiers[k] += v
	}
	for k, v := range o.Degraded {
		if s.Degraded == nil {
			s.Degraded = map[string]int{}
		}
		s.Degraded[k] += v
	}
}

// extractionStore is what the harness needs beyond the worker's own contract:
// enqueueing a job and reading its recorded outcome.
type extractionStore interface {
	consolidate.Store
	EnqueueJob(ctx context.Context, s domain.Scope, in domain.JobInput) (string, error)
}

// extractor runs the production extraction pipeline (tiers 1-4 and the
// consolidation rules) against the hub's store, one session at a time in
// dataset order, so a later session sees the facts an earlier one produced and
// supersession behaves as it does under `onemem serve`.
type extractor struct {
	worker *consolidate.Worker
	st     extractionStore
}

// newExtractor builds the worker with auto-accept at minConfidence: without
// auto-accept every candidate waits for review and the run would measure an
// empty fact table.
func newExtractor(st *postgres.Store, chatter llm.Chatter, embedder llm.Embedder, minConfidence float64) (*extractor, error) {
	ex := extract.New(extract.Config{
		Chatter:            chatter,
		Embedder:           embedder,
		PromptVersion:      extract.PromptVersion,
		BudgetCapability:   domain.CapabilityExtract,
		SkipShortRetention: true,
	})
	worker := consolidate.New(st, ex, consolidate.Config{
		Owner: "memeval",
		Batch: 1,
		Rules: consolidate.Rules{AutoAccept: true, MinConfidence: minConfidence},
	})
	return &extractor{worker: worker, st: st}, nil
}

// session enqueues one session_end job and drives the worker until nothing is
// claimable. A job that failed or was deferred for retry is counted, never
// hidden: the stats are read back from the job row the worker wrote.
func (e *extractor) session(ctx context.Context, sessionID string) (extractionStats, error) {
	scope := domain.Scope{TenantID: auth.SeedTenantID, UserID: auth.SeedUserID, AgentID: evalAgentID}
	jobID, err := e.st.EnqueueJob(ctx, scope, domain.JobInput{Kind: "extract", Trigger: "session_end", SessionID: sessionID})
	if err != nil {
		return extractionStats{}, fmt.Errorf("enqueue extract job: %w", err)
	}
	for {
		// A step error is the job's own failure, already written to its row
		// (status and error) and counted below from that row.
		done, _ := e.worker.Step(ctx)
		if ctx.Err() != nil {
			return extractionStats{}, ctx.Err()
		}
		if done == 0 {
			break
		}
	}
	job, err := e.st.Job(ctx, scope, jobID)
	if err != nil {
		return extractionStats{}, fmt.Errorf("read extract job: %w", err)
	}
	stats, err := jobStats(job)
	if err == nil && stats.JobsFailed > 0 {
		// Without its facts the system under test is another system.
		err = fmt.Errorf("extraction of session %s ended as %q: %s", sessionID, job.Status, job.Error)
	}
	return stats, err
}

// jobStats converts a finished job row into run counts.
func jobStats(job domain.Job) (extractionStats, error) {
	out := extractionStats{Jobs: 1}
	if job.Status != "done" {
		out.JobsFailed = 1
	}
	if len(job.Stats) == 0 {
		return out, nil
	}
	var stats consolidate.Stats
	if err := json.Unmarshal(job.Stats, &stats); err != nil {
		return out, fmt.Errorf("decode job stats: %w", err)
	}
	out.Turns = stats.Turns
	out.Candidates = stats.Candidates
	out.Created = stats.Created
	out.Accepted = stats.Accepted
	out.Held = stats.Held
	out.Rejected = stats.Rejected
	if len(stats.Tiers) > 0 {
		out.Tiers = map[string]int{}
		for k, v := range stats.Tiers {
			out.Tiers[k] = v
		}
	}
	if len(stats.Degraded) > 0 {
		out.Degraded = map[string]int{}
		for _, d := range stats.Degraded {
			out.Degraded[d]++
		}
	}
	return out, nil
}

// sortedKeys returns map keys in a stable order for printing.
func sortedKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
