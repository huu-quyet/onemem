package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
)

const (
	defaultPage = 50
	maxPage     = 200
)

func pageSize(n int) int {
	if n <= 0 {
		return defaultPage
	}
	return min(n, maxPage)
}

// SearchSessions lists the caller's sessions, newest first.
func (s *Store) SearchSessions(ctx context.Context, scope domain.Scope, q domain.SessionQuery) ([]domain.Session, error) {
	where, args := " WHERE tenant_id = $1 AND user_id = $2", []any{scope.TenantID, scope.UserID}
	add := func(cond string, value any) {
		args = append(args, value)
		where += fmt.Sprintf(" AND "+cond, len(args))
	}
	if q.AgentID != "" {
		add("agent_id = $%d", q.AgentID)
	}
	if q.HostSessionID != "" {
		add("host_session_id = $%d", q.HostSessionID)
	}
	if !q.From.IsZero() {
		add("started_at >= $%d", q.From)
	}
	if !q.To.IsZero() {
		add("started_at < $%d", q.To)
	}
	if q.Before.ID != "" {
		args = append(args, q.Before.StartedAt, q.Before.ID)
		where += fmt.Sprintf(" AND (started_at, id) < ($%d, $%d::uuid)", len(args)-1, len(args))
	}
	args = append(args, pageSize(q.Limit))

	var out []domain.Session
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, sessionSelect+where+
			fmt.Sprintf(" ORDER BY started_at DESC, id DESC LIMIT $%d", len(args)), args...)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Session, error) {
			var sess domain.Session
			err := scanSession(row, &sess)
			return sess, err
		})
		return err
	})
	return out, err
}

// SessionEvents reads a page of one session's journal in seq order.
func (s *Store) SessionEvents(ctx context.Context, scope domain.Scope, q domain.TimelineQuery) ([]event.Event, error) {
	var out []event.Event
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, eventColumns+`
			 WHERE tenant_id = $1 AND user_id = $2 AND session_id = $3 AND seq > $4
			   AND ($5 = '' OR turn_id = $5) AND ($6 = '' OR run_id = $6)
			 ORDER BY seq LIMIT $7`,
			scope.TenantID, scope.UserID, q.SessionID, q.AfterSeq, q.TurnID, q.RunID, pageSize(q.Limit))
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (event.Event, error) { return s.scanEvent(row) })
		return err
	})
	return out, err
}

// SessionRuns groups one session's journal by turn and run, in order of first
// appearance. Events that name neither are left out.
func (s *Store) SessionRuns(ctx context.Context, scope domain.Scope, q domain.TimelineQuery) ([]domain.RunSummary, error) {
	var out []domain.RunSummary
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT coalesce(turn_id, ''), coalesce(run_id, ''), coalesce(max(parent_run_id), ''), min(agent_id),
			       min(seq), max(seq), min(ts), max(ts), count(*),
			       count(*) FILTER (WHERE kind = 'tool_call'),
			       count(*) FILTER (WHERE kind = 'tool_result' AND tool->>'ok' = 'false'),
			       coalesce(sum((tokens->>'input')::bigint), 0)::bigint,
			       coalesce(sum((tokens->>'output')::bigint), 0)::bigint
			  FROM onemem.events
			 WHERE tenant_id = $1 AND user_id = $2 AND session_id = $3
			   AND (turn_id IS NOT NULL OR run_id IS NOT NULL)
			   AND ($5 = '' OR turn_id = $5)
			 GROUP BY turn_id, run_id
			HAVING min(seq) > $4
			 ORDER BY min(seq) LIMIT $6`,
			scope.TenantID, scope.UserID, q.SessionID, q.AfterSeq, q.TurnID, pageSize(q.Limit))
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, pgx.RowToStructByPos[domain.RunSummary])
		return err
	})
	return out, err
}
