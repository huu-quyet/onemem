package consolidate

import (
	"context"

	"github.com/huu-quyet/onemem/internal/domain"
)

// Enqueuer is the store method the queue needs.
type Enqueuer interface {
	EnqueueJob(ctx context.Context, s domain.Scope, in domain.JobInput) (string, error)
}

// Queue writes extraction windows to consolidation_jobs. It is what the HTTP
// layer calls after a turn is accepted, so the request pays for one insert and
// never for a model call.
type Queue struct {
	st Enqueuer
}

// NewQueue builds a queue over a store.
func NewQueue(st Enqueuer) *Queue { return &Queue{st: st} }

// Enqueue records one window. A queued or running job for the same user and kind
// absorbs the request, which is what keeps a long session from queuing a window
// per turn.
func (q *Queue) Enqueue(ctx context.Context, scope domain.Scope, in domain.JobInput) error {
	if in.Kind == "" {
		in.Kind = "extract"
	}
	if in.Trigger == "" {
		in.Trigger = "turn"
	}
	_, err := q.st.EnqueueJob(ctx, scope, in)
	return err
}
