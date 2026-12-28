package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
)

// ListFacts returns every current fact for export.
func (s *Store) ListFacts(ctx context.Context, scope domain.Scope) ([]domain.FactHit, error) {
	var out []domain.FactHit
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id::text, kind, statement, confidence, valid_from, source_event_ids::text[]
			  FROM onemem.memory_facts
			 WHERE tenant_id = $1 AND user_id = $2 AND valid_to IS NULL AND tx_to IS NULL
			 ORDER BY valid_from, id`, scope.TenantID, scope.UserID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var f domain.FactHit
			if err := rows.Scan(&f.ID, &f.Kind, &f.Statement, &f.Confidence, &f.ValidFrom, &f.SourceEventIDs); err != nil {
				return err
			}
			out = append(out, f)
		}
		return rows.Err()
	})
	return out, err
}

// KnownFacts returns the newest current facts an extraction may compare with:
// the user's own and those of the project in scope. Another project's fact is
// left out, or it would silence the same statement made here.
func (s *Store) KnownFacts(ctx context.Context, scope domain.Scope, limit int) ([]domain.FactHit, error) {
	var out []domain.FactHit
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id::text, kind, statement
			  FROM onemem.memory_facts
			 WHERE tenant_id = $1 AND user_id = $2 AND valid_to IS NULL AND tx_to IS NULL
			   AND (scope <> 'project' OR scope_key = $3)
			 ORDER BY valid_from DESC, statement, id
			 LIMIT $4`, scope.TenantID, scope.UserID, scope.ScopeKey, limit)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.FactHit, error) {
			var f domain.FactHit
			err := row.Scan(&f.ID, &f.Kind, &f.Statement)
			return f, err
		})
		return err
	})
	return out, err
}

// ListSessions returns sessions for export.
func (s *Store) ListSessions(ctx context.Context, scope domain.Scope) ([]domain.Session, error) {
	var out []domain.Session
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id::text, tenant_id::text, user_id::text, agent_id, host_session_id,
			       coalesce(parent_session_id::text,''), source, status, coalesce(cwd,''),
			       coalesce(model,''), last_seq, started_at, ended_at
			  FROM onemem.sessions WHERE tenant_id = $1 AND user_id = $2 ORDER BY started_at, id`,
			scope.TenantID, scope.UserID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var x domain.Session
			if err := rows.Scan(&x.ID, &x.TenantID, &x.UserID, &x.AgentID, &x.HostSessionID,
				&x.ParentSessionID, &x.Source, &x.Status, &x.Cwd, &x.Model,
				&x.LastSeq, &x.StartedAt, &x.EndedAt); err != nil {
				return err
			}
			out = append(out, x)
		}
		return rows.Err()
	})
	return out, err
}
