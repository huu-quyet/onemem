package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
)

const maxHabitsPerKind = 500

// projectHabits records what the event worked with. The epochs stay put: habits
// are read on every recall that asks for them and never cached.
func projectHabits(ctx context.Context, tx pgx.Tx, scope domain.Scope, ev *event.Event) error {
	entities := domain.EventEntities(ev)
	if len(entities) == 0 {
		return nil
	}
	turn := ev.EventID
	if ev.TurnID != "" {
		turn = ev.SessionID + "/" + ev.TurnID // hosts may number turns per session
	}
	observed, err := time.Parse(time.RFC3339Nano, ev.Ts)
	if err != nil {
		observed = time.Now().UTC()
	}
	for _, e := range entities {
		if _, err := tx.Exec(ctx, `
			INSERT INTO onemem.habit_observations
			  (tenant_id, user_id, agent_id, scope_key, event_id, turn_key,
			   kind, entity_type, entity_id, name, alias, observed_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
			ON CONFLICT DO NOTHING`,
			scope.TenantID, ev.UserID, ev.AgentID, domain.EventScopeKey(ev), ev.EventID, turn,
			e.Kind, e.Type, e.ID, e.Name, e.Alias, observed); err != nil {
			return err
		}
	}
	return nil
}

// Habits ranks the entities the user keeps working with, most turns first within
// each kind. Observations made in a project count only inside that project.
func (s *Store) Habits(ctx context.Context, scope domain.Scope, q domain.HabitQuery) ([]domain.Habit, error) {
	perKind := q.PerKind
	if perKind <= 0 || perKind > maxHabitsPerKind {
		perKind = maxHabitsPerKind
	}
	var out []domain.Habit
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			WITH counted AS (
				SELECT kind, entity_type, entity_id,
				       (array_agg(name ORDER BY observed_at DESC))[1] AS name,
				       (array_agg(DISTINCT alias) FILTER (WHERE alias <> ''))[1:10] AS aliases,
				       count(DISTINCT turn_key) AS turns,
				       max(observed_at) AS last_seen,
				       (array_agg(event_id ORDER BY observed_at DESC))[1] AS last_event
				  FROM onemem.habit_observations
				 WHERE tenant_id = $1 AND user_id = $2
				   AND scope_key IN ('', $3)
				   AND ($4 = '' OR kind = $4)
				   AND ($5 = '' OR entity_type = $5)
				   AND ($6 = '' OR agent_id = $6)
				   AND ($7::timestamptz IS NULL OR observed_at >= $7)
				 GROUP BY kind, entity_type, entity_id
			), ranked AS (
				SELECT *, row_number() OVER (PARTITION BY kind ORDER BY turns DESC, last_seen DESC, entity_id) AS place
				  FROM counted WHERE turns >= $8
			)
			SELECT kind, entity_type, entity_id, name, coalesce(aliases, '{}'), turns, last_seen, last_event::text
			  FROM ranked WHERE place <= $9
			 ORDER BY kind, place`,
			scope.TenantID, scope.UserID, scope.ScopeKey, q.Kind, q.Type, q.AgentID, q.Since, q.MinCount, perKind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var h domain.Habit
			if err := rows.Scan(&h.Kind, &h.Type, &h.EntityID, &h.Name, &h.Aliases, &h.Count, &h.LastSeen, &h.EventID); err != nil {
				return err
			}
			out = append(out, h)
		}
		return rows.Err()
	})
	return out, err
}
