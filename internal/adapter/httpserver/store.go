package httpserver

import (
	"context"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/usecase/export"
	"github.com/huu-quyet/onemem/internal/usecase/memory"
	"github.com/huu-quyet/onemem/internal/usecase/recall"
)

// Store is what the HTTP surface needs: the stores of the use cases it runs plus
// the reads and writes its handlers make directly.
type Store interface {
	recall.Store
	memory.CompactionStore
	memory.EpisodeStore
	export.Store
	scimDirectory

	Ping(ctx context.Context) error
	SchemaVersion(ctx context.Context) (int, error)
	SearchSessions(ctx context.Context, s domain.Scope, q domain.SessionQuery) ([]domain.Session, error)
	SessionEvents(ctx context.Context, s domain.Scope, q domain.TimelineQuery) ([]event.Event, error)
	SessionRuns(ctx context.Context, s domain.Scope, q domain.TimelineQuery) ([]domain.RunSummary, error)
	Forget(ctx context.Context, s domain.Scope, sel domain.ForgetSelector, dryRun bool) (domain.ForgetResult, error)
	InsertAudit(ctx context.Context, s domain.Scope, action, targetType, targetID string, detail map[string]any) error
	PutProfile(ctx context.Context, s domain.Scope, in domain.ProfileInput) (domain.Profile, error)
	ListEpisodes(ctx context.Context, s domain.Scope, q domain.EpisodeQuery) ([]domain.Episode, error)

	PutSkill(ctx context.Context, s domain.Scope, in domain.SkillInput) (domain.Skill, error)
	SkillByID(ctx context.Context, s domain.Scope, id string) (domain.Skill, error)
	ListSkills(ctx context.Context, s domain.Scope, q domain.RegistryQuery) ([]domain.Skill, error)
	PutProcedure(ctx context.Context, s domain.Scope, in domain.ProcedureInput) (domain.Procedure, error)
	ProcedureByID(ctx context.Context, s domain.Scope, id string) (domain.Procedure, error)
	ListProcedures(ctx context.Context, s domain.Scope, q domain.RegistryQuery) ([]domain.Procedure, error)
	StartProcedureRun(ctx context.Context, s domain.Scope, in domain.ProcedureRunInput) (domain.ProcedureRun, error)
	FinishProcedureRun(ctx context.Context, s domain.Scope, runID string, in domain.ProcedureRunFinish) (domain.ProcedureRun, error)
	ProcedureRuns(ctx context.Context, s domain.Scope, procedureID string, limit int) ([]domain.ProcedureRun, error)

	LookupIdempotency(ctx context.Context, s domain.Scope, endpoint, key string) (domain.IdempotencyRecord, bool, error)
	SaveIdempotency(ctx context.Context, s domain.Scope, endpoint, key string, rec domain.IdempotencyRecord, ttl time.Duration) error
}

// scimDirectory manages the human users of one tenant for an identity provider.
type scimDirectory interface {
	TenantBySlug(ctx context.Context, slug string) (string, error)
	ListScimUsers(ctx context.Context, tenantID string) ([]domain.ScimUser, error)
	ScimUserByID(ctx context.Context, tenantID, id string) (domain.ScimUser, error)
	CreateScimUser(ctx context.Context, tenantID, externalID, userName, issuer string) (domain.ScimUser, error)
	UpdateScimUser(ctx context.Context, tenantID, id, userName string, active bool) (domain.ScimUser, error)
	DisableScimUser(ctx context.Context, tenantID, id string) error
}
