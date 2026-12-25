package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/usecase/memory"
)

// WithSessionLock runs fn on the transaction that holds the session row. The
// lock serializes compactions across every process that shares the database,
// and orders them against appends and forgets of the same session.
func (s *Store) WithSessionLock(ctx context.Context, scope domain.Scope, sessionID string, fn func(memory.CompactionTx) error) error {
	return s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		if err := lockSession(ctx, tx, scope, sessionID); err != nil {
			return err
		}
		return fn(&compactionTx{store: s, tx: tx, scope: scope})
	})
}

// lockSession does not use FOR UPDATE: that would also block the foreign key
// check of every row that names the session, and such a writer may already hold
// an event the caller waits for.
func lockSession(ctx context.Context, tx pgx.Tx, scope domain.Scope, sessionID string) error {
	_, err := tx.Exec(ctx, `
		SELECT 1 FROM onemem.sessions
		 WHERE tenant_id = $1 AND user_id = $2 AND id = $3 FOR NO KEY UPDATE`,
		scope.TenantID, scope.UserID, sessionID)
	return err
}

type compactionTx struct {
	store *Store
	tx    pgx.Tx
	scope domain.Scope
}

func (c *compactionTx) AppendEvents(ctx context.Context, evs []event.Event) error {
	_, err := c.store.appendEvents(ctx, c.tx, c.scope, evs)
	return err
}

func (c *compactionTx) BumpCold(ctx context.Context) error {
	return bumpEpoch(ctx, c.tx, c.scope, "epoch_cold", 1)
}

func (c *compactionTx) EventsBySession(ctx context.Context, sessionID string) ([]event.Event, error) {
	return c.store.eventsBySession(ctx, c.tx, c.scope, sessionID)
}

func (c *compactionTx) MaxCompactionGeneration(ctx context.Context, sessionID string) (int, error) {
	return maxCompactionGeneration(ctx, c.tx, c.scope, sessionID)
}

// MaxCompactionGeneration returns the highest summary generation of a session.
func (s *Store) MaxCompactionGeneration(ctx context.Context, scope domain.Scope, sessionID string) (int, error) {
	var gen int
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		var err error
		gen, err = maxCompactionGeneration(ctx, tx, scope, sessionID)
		return err
	})
	return gen, err
}

func maxCompactionGeneration(ctx context.Context, tx pgx.Tx, scope domain.Scope, sessionID string) (int, error) {
	var gen int
	err := tx.QueryRow(ctx, `
		SELECT coalesce(max((compaction->>'generation')::int), 0)
		  FROM onemem.events
		 WHERE tenant_id = $1 AND user_id = $2 AND session_id = $3
		   AND kind = 'compaction' AND compaction->>'phase' = 'post'`,
		scope.TenantID, scope.UserID, sessionID).Scan(&gen)
	return gen, err
}
