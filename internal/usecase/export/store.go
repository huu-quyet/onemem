package export

import (
	"context"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
)

// Store is what an export reads.
type Store interface {
	ActiveProfile(ctx context.Context, s domain.Scope) (domain.Profile, bool, error)
	EventsBySession(ctx context.Context, s domain.Scope, sessionID string) ([]event.Event, error)
	ListFacts(ctx context.Context, s domain.Scope) ([]domain.FactHit, error)
	ListSessions(ctx context.Context, s domain.Scope) ([]domain.Session, error)
}
