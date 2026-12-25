package retrieve

import (
	"context"

	"github.com/huu-quyet/onemem/internal/domain"
)

// Store is the set of recall sources. RecallFactsVector must filter by tenant,
// user, kind and time before scoring, so one tenant never crowds out another.
type Store interface {
	IndexMeta(ctx context.Context) (domain.IndexMeta, error)
	RecallFacts(ctx context.Context, s domain.Scope, q domain.Query) ([]domain.FactHit, error)
	RecallFactsVector(ctx context.Context, s domain.Scope, q domain.Query, vec []float32) ([]domain.FactHit, error)
	RecallFactsGraph(ctx context.Context, s domain.Scope, q domain.Query) ([]domain.FactHit, error)
	RecallEvents(ctx context.Context, s domain.Scope, q domain.Query) ([]domain.EventHit, error)
	RecallLessons(ctx context.Context, s domain.Scope, q domain.Query) ([]domain.LessonHit, error)
	RecallDecisions(ctx context.Context, s domain.Scope, q domain.Query) ([]domain.DecisionHit, error)
	RecallDecisionsVector(ctx context.Context, s domain.Scope, q domain.Query, vec []float32) ([]domain.DecisionHit, error)
}
