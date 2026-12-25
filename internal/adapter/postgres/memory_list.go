package postgres

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
)

// memoryLists has one SELECT per kind, with the columns of domain.MemoryRecord in
// order. m is the table that the conditions below name.
var memoryLists = map[string]string{
	domain.ListFacts: `
SELECT m.id::text, CASE WHEN m.valid_to IS NULL AND m.tx_to IS NULL THEN 'current' ELSE 'past' END AS status,
       m.statement, coalesce(m.subject, ''), coalesce(m.predicate, ''), coalesce(m.object, ''), '', '', '', '',
       coalesce((SELECT o.statement FROM onemem.memory_facts o
                  WHERE o.id = m.supersedes_id AND o.tenant_id = m.tenant_id AND o.user_id = m.user_id
                    AND o.statement <> '[REDACTED]'), ''),
       m.scope_key, m.confidence, m.source_event_ids::text[], m.created_at, m.valid_from, m.valid_to
  FROM onemem.memory_facts m WHERE m.statement <> '[REDACTED]'`,
	domain.ListDecisions: `
SELECT m.id::text, m.status, m.statement, '', '', '', m.topic, m.rationale, '', '',
       coalesce((SELECT o.statement FROM onemem.decisions o
                  WHERE o.event_id = m.supersedes_id AND o.tenant_id = m.tenant_id AND o.user_id = m.user_id), ''),
       m.scope_key, 1.0::float8, array_append(array_remove(m.source_event_ids, m.event_id), m.event_id)::text[],
       m.created_at, m.valid_from, m.valid_to
  FROM onemem.decisions m WHERE true`,
	domain.ListLessons: `
SELECT m.id::text, 'current', m.statement, '', '', '', '', '', m.mistake, m.guard, '',
       m.scope_key, m.confidence, array_append(array_remove(m.source_event_ids, m.event_id), m.event_id)::text[],
       m.created_at, NULL::timestamptz, NULL::timestamptz
  FROM onemem.lessons m WHERE true`,
	domain.ListCandidates: `
SELECT m.id::text, m.status, coalesce(m.payload->>'statement', ''), coalesce(m.payload->>'subject', ''),
       coalesce(m.payload->>'predicate', ''), coalesce(m.payload->>'object', ''), '', '', '', '', '',
       '', m.confidence, m.source_event_ids::text[], m.created_at, NULL::timestamptz, NULL::timestamptz
  FROM onemem.memory_candidates m WHERE true`,
}

var likeEscaper = strings.NewReplacer("\\", "\\\\", "%", "\\%", "_", "\\_")

// ListMemories pages through one kind of the user's memory, newest first.
func (s *Store) ListMemories(ctx context.Context, scope domain.Scope, q domain.MemoryQuery) ([]domain.MemoryRecord, error) {
	query, ok := memoryLists[q.Kind]
	if !ok {
		return nil, fmt.Errorf("no list of %q", q.Kind)
	}
	args := []any{scope.TenantID, scope.UserID}
	query += " AND m.tenant_id = $1 AND m.user_id = $2"
	add := func(cond string, value any) {
		args = append(args, value)
		query += fmt.Sprintf(" AND "+cond, len(args))
	}
	text, sources := "m.statement", "m.source_event_ids"
	switch q.Kind {
	case domain.ListCandidates:
		text = "m.payload->>'statement'"
	case domain.ListDecisions, domain.ListLessons:
		sources = "array_append(m.source_event_ids, m.event_id)"
	}
	switch {
	case q.Status == "" || q.Kind == domain.ListLessons:
	case q.Kind == domain.ListFacts && q.Status == "current":
		query += " AND m.valid_to IS NULL AND m.tx_to IS NULL"
	case q.Kind == domain.ListFacts:
		query += " AND (m.valid_to IS NOT NULL OR m.tx_to IS NOT NULL)"
	default:
		add("m.status = $%d", q.Status)
	}
	if len(q.IDs) > 0 {
		add("m.id = ANY($%d::text[]::uuid[])", q.IDs)
	}
	if q.Text != "" {
		add(text+" ILIKE $%d", "%"+likeEscaper.Replace(q.Text)+"%")
	}
	if q.SessionID != "" {
		args = append(args, q.SessionID, q.TurnID)
		query += fmt.Sprintf(` AND `+sources+` && ARRAY(
			SELECT e.id FROM onemem.events e
			 WHERE e.tenant_id = $1 AND e.user_id = $2 AND e.session_id = $%d AND ($%d = '' OR e.turn_id = $%[2]d))`,
			len(args)-1, len(args))
	}
	if q.Before.ID != "" {
		args = append(args, q.Before.StartedAt, q.Before.ID)
		query += fmt.Sprintf(" AND (m.created_at, m.id) < ($%d, $%d::uuid)", len(args)-1, len(args))
	}
	args = append(args, pageSize(q.Limit))
	query += fmt.Sprintf(" ORDER BY m.created_at DESC, m.id DESC LIMIT $%d", len(args))

	var out []domain.MemoryRecord
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, query, args...)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, pgx.RowToStructByPos[domain.MemoryRecord])
		return err
	})
	return out, err
}

// MemoryOverview counts what is stored about the user, and by which agents.
func (s *Store) MemoryOverview(ctx context.Context, scope domain.Scope) (domain.MemoryOverview, error) {
	var out domain.MemoryOverview
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
SELECT (SELECT count(*) FROM onemem.memory_facts
         WHERE tenant_id = $1 AND user_id = $2 AND valid_to IS NULL AND tx_to IS NULL),
       (SELECT count(*) FROM onemem.memory_candidates WHERE tenant_id = $1 AND user_id = $2 AND status = 'pending'),
       (SELECT count(*) FROM onemem.decisions WHERE tenant_id = $1 AND user_id = $2 AND status = 'accepted'),
       (SELECT count(*) FROM onemem.lessons WHERE tenant_id = $1 AND user_id = $2),
       (SELECT count(*) FROM onemem.recall_traces WHERE tenant_id = $1 AND user_id = $2)`,
			scope.TenantID, scope.UserID).Scan(&out.Facts, &out.PendingCandidates, &out.Decisions, &out.Lessons, &out.Recalls); err != nil {
			return err
		}
		// last_seq counts the events of a session without reading the journal.
		rows, err := tx.Query(ctx, `
SELECT agent_id, count(*), coalesce(sum(last_seq + 1), 0)::bigint, max(updated_at)
  FROM onemem.sessions WHERE tenant_id = $1 AND user_id = $2
 GROUP BY agent_id ORDER BY max(updated_at) DESC, agent_id LIMIT 200`, scope.TenantID, scope.UserID)
		if err != nil {
			return err
		}
		out.Agents, err = pgx.CollectRows(rows, pgx.RowToStructByPos[domain.AgentActivity])
		return err
	})
	return out, err
}
