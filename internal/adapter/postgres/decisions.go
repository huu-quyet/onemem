package postgres

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
)

// projectDecision writes the decision register row for a decision event.
// confirmed_by comes from the server-stamped x-exp.confirmed_by value; the
// projection never invents a confirmer.
func projectDecision(ctx context.Context, tx pgx.Tx, scope domain.Scope, ev *event.Event) error {
	stmt := ""
	if ev.Content != nil {
		stmt = strings.TrimSpace(*ev.Content)
	}
	if stmt == "" {
		return nil
	}

	status := "proposed"
	topic := ""
	rationale := ""
	alternatives := []string{}
	supersedes := ""
	if ev.Decision != nil {
		if ev.Decision.Status != "" {
			status = ev.Decision.Status
		}
		topic = strings.TrimSpace(ev.Decision.Scope)
		rationale = strings.TrimSpace(ev.Decision.Rationale)
		// Copy into the non-nil slice: nil is sent as NULL and the column is
		// NOT NULL, so a decision without alternatives would be refused.
		alternatives = append(alternatives, ev.Decision.Alternatives[:min(len(ev.Decision.Alternatives), 16)]...)
		supersedes = strings.TrimSpace(ev.Decision.SupersedesEventID)
	}

	// A malformed key leaves the row user-scoped instead of failing the CHECK.
	rowScope, scopeKey := domain.RowScope(domain.EventScopeKey(ev))
	confirmedBy := domain.ExtraString(ev, "x-exp.confirmed_by")
	if !domain.IsUUID(confirmedBy) {
		confirmedBy = ""
	}
	var confirmedAt any
	if confirmedBy != "" {
		confirmedAt = time.Now().UTC()
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO onemem.decisions
		  (id, tenant_id, user_id, agent_id, session_id, event_id, scope, scope_key,
		   status, statement, rationale, alternatives, confirmed_by, confirmed_at,
		   supersedes_id, source_event_ids, topic)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15,
		        $16::text[]::uuid[], $17)
		ON CONFLICT (tenant_id, event_id) DO NOTHING`,
		event.NewUUIDv7(), scope.TenantID, ev.UserID, domain.NullIfEmpty(ev.AgentID),
		domain.NullIfEmpty(ev.SessionID), ev.EventID, rowScope, scopeKey, status, stmt,
		rationale, alternatives, domain.NullIfEmpty(confirmedBy), confirmedAt,
		domain.NullIfEmpty(supersedes), []string{ev.EventID}, topic); err != nil {
		return err
	}

	if status == "accepted" && domain.IsUUID(supersedes) {
		if _, err := tx.Exec(ctx, `
			UPDATE onemem.decisions SET status = 'superseded', updated_at = now()
			WHERE tenant_id = $1 AND event_id::text = $2 AND status <> 'superseded'`,
			scope.TenantID, supersedes); err != nil {
			return err
		}
	}
	return bumpEpoch(ctx, tx, scope, "epoch_hot", 1)
}

// projectLesson writes a lesson row when the event carries x-exp.lesson.
func projectLesson(ctx context.Context, tx pgx.Tx, scope domain.Scope, ev *event.Event) error {
	var payload struct {
		Mistake string `json:"mistake"`
		Guard   string `json:"guard"`
	}
	if !domain.ExtraJSON(ev, "x-exp.lesson", &payload) {
		return nil
	}
	mistake := strings.TrimSpace(payload.Mistake)
	guard := strings.TrimSpace(payload.Guard)
	stmt := ""
	if ev.Content != nil {
		stmt = strings.TrimSpace(*ev.Content)
	}
	if stmt == "" {
		stmt = mistake
	}
	if stmt == "" && guard == "" {
		return nil
	}
	if stmt == "" {
		stmt = guard
	}

	// A malformed key leaves the row user-scoped instead of failing the CHECK.
	rowScope, scopeKey := domain.RowScope(domain.EventScopeKey(ev))

	var decisionID any
	if ev.Kind == event.KindDecision {
		var id string
		err := tx.QueryRow(ctx, `
			SELECT id::text FROM onemem.decisions
			WHERE tenant_id = $1 AND event_id = $2`, scope.TenantID, ev.EventID).Scan(&id)
		if err != nil && err != pgx.ErrNoRows {
			return err
		}
		if err == nil {
			decisionID = id
		}
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO onemem.lessons
		  (id, tenant_id, user_id, agent_id, event_id, decision_id, scope, scope_key,
		   statement, mistake, guard, source_event_ids)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12::text[]::uuid[])
		ON CONFLICT (tenant_id, event_id) DO NOTHING`,
		event.NewUUIDv7(), scope.TenantID, ev.UserID, domain.NullIfEmpty(ev.AgentID),
		ev.EventID, decisionID, rowScope, scopeKey, stmt, mistake, guard,
		[]string{ev.EventID}); err != nil {
		return err
	}
	return bumpEpoch(ctx, tx, scope, "epoch_hot", 1)
}

// Decisions lists the user's decision register, newest first.
func (s *Store) Decisions(ctx context.Context, scope domain.Scope, limit int) ([]domain.Decision, error) {
	limit = clampLimit(limit)
	var out []domain.Decision
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id::text, statement, status, topic, rationale, alternatives, scope, scope_key,
			       coalesce(confirmed_by::text, ''), confirmed_at, coalesce(session_id::text, ''),
			       event_id::text, source_event_ids::text[], created_at
			FROM onemem.decisions
			WHERE tenant_id = $1 AND user_id = $2
			ORDER BY created_at DESC, id DESC
			LIMIT $3`, scope.TenantID, scope.UserID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var d domain.Decision
			if err := rows.Scan(&d.ID, &d.Statement, &d.Status, &d.Topic, &d.Rationale, &d.Alternatives,
				&d.Scope, &d.ScopeKey, &d.ConfirmedBy, &d.ConfirmedAt, &d.SessionID,
				&d.EventID, &d.SourceEventIDs, &d.CreatedAt); err != nil {
				return err
			}
			out = append(out, d)
		}
		return rows.Err()
	})
	return out, err
}

// Lessons lists the user's lessons, newest first.
func (s *Store) Lessons(ctx context.Context, scope domain.Scope, limit int) ([]domain.Lesson, error) {
	limit = clampLimit(limit)
	var out []domain.Lesson
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id::text, statement, mistake, guard, scope, scope_key,
			       coalesce(decision_id::text, ''), event_id::text, confidence,
			       source_event_ids::text[], created_at
			FROM onemem.lessons
			WHERE tenant_id = $1 AND user_id = $2
			ORDER BY created_at DESC, id DESC
			LIMIT $3`, scope.TenantID, scope.UserID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var l domain.Lesson
			if err := rows.Scan(&l.ID, &l.Statement, &l.Mistake, &l.Guard, &l.Scope,
				&l.ScopeKey, &l.DecisionID, &l.EventID, &l.Confidence,
				&l.SourceEventIDs, &l.CreatedAt); err != nil {
				return err
			}
			out = append(out, l)
		}
		return rows.Err()
	})
	return out, err
}

// clampLimit bounds a register page size to a sane default and maximum.
func clampLimit(limit int) int {
	if limit <= 0 {
		return 50
	}
	if limit > 200 {
		return 200
	}
	return limit
}
