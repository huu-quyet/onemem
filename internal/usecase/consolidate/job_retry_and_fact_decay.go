package consolidate

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/usecase/extract"
)

// errPermanent marks a job failure no retry can fix.
var errPermanent = errors.New("consolidate: permanent job failure")

// retryAt decides whether a failed job goes back to the queue and when. The
// delay doubles per attempt from RetryBase up to RetryMax; job.Attempts counts
// the lease that just failed.
func (w *Worker) retryAt(job domain.Job, cause error, now time.Time) (time.Time, bool) {
	if errors.Is(cause, errPermanent) || job.Attempts >= w.cfg.MaxAttempts {
		return time.Time{}, false
	}
	return now.Add(RetryDelay(w.cfg.RetryBase, w.cfg.RetryMax, job.Attempts)), true
}

// modelOutage is the failure behind a window the model never read, or nil. What
// the rules found is stored already; without another attempt the rest would be
// lost. A spent budget or an unusable answer would only repeat, so neither counts.
func modelOutage(degraded []string) error {
	for _, code := range degraded {
		switch code {
		case llm.CodeUnavailable, llm.CodeTimeout, llm.CodeUnauthorized, extract.DegradedBudgetStore:
			return fmt.Errorf("consolidate: window not read by the model: %s", code)
		}
	}
	return nil
}

// RetryDelay is base·2^(attempt−1), capped at max. attempt counts from 1.
func RetryDelay(base, max time.Duration, attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	d := base
	for i := 1; i < attempt; i++ {
		d *= 2
		if d >= max || d <= 0 {
			return max
		}
	}
	if d > max {
		return max
	}
	return d
}

// retryJob puts a failed job back in the queue behind its backoff. If the
// write fails the lease still expires, and the claim retries or fails the job
// under the same attempts cap, so the window is not lost either way.
func (w *Worker) retryJob(ctx context.Context, scope domain.Scope, jobID string, notBefore time.Time, stats Stats, cause error) {
	if err := w.st.RetryJob(ctx, scope, jobID, w.cfg.Owner, notBefore, statsPayload(stats), errText(cause)); err != nil {
		w.log.Warn("retry job failed", "job", jobID, "err", err)
	}
}

// decay lowers the confidence of the user's stale facts after a successful job.
// It runs in the worker, never on a request, and a failure only logs: decay is
// maintenance and must not turn a finished extraction into a failed one.
func (w *Worker) decay(ctx context.Context, scope domain.Scope) {
	if w.cfg.DecayHalfLife < 0 {
		return
	}
	n, err := w.st.DecayFacts(ctx, scope, domain.FactDecay{
		Now:      time.Now().UTC(),
		HalfLife: w.cfg.DecayHalfLife,
		Floor:    w.cfg.DecayFloor,
		MinStep:  w.cfg.DecayStep,
	}, 0)
	if err != nil {
		w.log.Warn("fact decay failed", "err", err)
		return
	}
	if n > 0 {
		w.log.Debug("decayed facts", "count", n)
	}
}
