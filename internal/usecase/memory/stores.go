package memory

import (
	"context"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
)

// CompactionStore is what a session compaction reads and writes.
type CompactionStore interface {
	AppendEvents(ctx context.Context, s domain.Scope, evs []event.Event, replay bool) (domain.Receipt, error)
	BumpCold(ctx context.Context, s domain.Scope, n int64) error
	Epochs(ctx context.Context, s domain.Scope) (cold, hot int64, err error)
	EventsBySession(ctx context.Context, s domain.Scope, sessionID string) ([]event.Event, error)
	GetSession(ctx context.Context, s domain.Scope, sessionID string) (domain.Session, error)
	MaxCompactionGeneration(ctx context.Context, s domain.Scope, sessionID string) (int, error)
	WithSessionLock(ctx context.Context, s domain.Scope, sessionID string, fn func() error) error
}

// RegistryStore searches skills and procedures and moves them through their
// lifecycle.
type RegistryStore interface {
	SearchSkills(ctx context.Context, s domain.Scope, q domain.RegistryQuery, text string, vec []float32) ([]domain.SkillHit, error)
	PromoteSkill(ctx context.Context, s domain.Scope, id string) (domain.Skill, error)
	DeprecateSkill(ctx context.Context, s domain.Scope, id string) (domain.Skill, error)
	SearchProcedures(ctx context.Context, s domain.Scope, q domain.RegistryQuery, text string, vec []float32) ([]domain.ProcedureHit, error)
	PromoteProcedure(ctx context.Context, s domain.Scope, id string, minRuns int, minRate float64) (domain.Procedure, error)
	DeprecateProcedure(ctx context.Context, s domain.Scope, id string) (domain.Procedure, error)
}

// EpisodeStore rebuilds the task windows of one session from its journal.
type EpisodeStore interface {
	BumpCold(ctx context.Context, s domain.Scope, n int64) error
	EventsBySession(ctx context.Context, s domain.Scope, sessionID string) ([]event.Event, error)
	ReplaceEpisodes(ctx context.Context, s domain.Scope, sessionID string, eps []domain.EpisodeInput) (int, error)
}
