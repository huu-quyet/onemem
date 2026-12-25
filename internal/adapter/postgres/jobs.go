package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
)

// EnqueueJob queues one extraction window. When the user already has an open
// job, a queued job of the same session is widened; any other window is parked
// as a follow-up so the turns are extracted once the open job ends.
func (s *Store) EnqueueJob(ctx context.Context, scope domain.Scope, in domain.JobInput) (string, error) {
	if in.Kind == "" {
		in.Kind = "extract"
	}
	if in.Trigger == "" {
		in.Trigger = "turn"
	}
	start, end := in.WindowStart, in.WindowEnd
	if end.IsZero() && !start.IsZero() {
		end = start
	}
	startArg, endArg := nullTime(start), nullTime(end)
	var jobID string
	// The open job can finish between a refused insert and the read of it; one
	// more round then simply inserts.
	for attempt := 0; attempt < 3; attempt++ {
		var absorbed bool
		jobID = event.NewUUIDv7()
		err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `
INSERT INTO onemem.consolidation_jobs
  (id, tenant_id, user_id, kind, trigger, session_id, window_start, window_end)
VALUES ($1, $2, $3, $4, $5, nullif($6, '')::uuid, $7, $8)
ON CONFLICT DO NOTHING`,
				jobID, scope.TenantID, scope.UserID, in.Kind, in.Trigger,
				in.SessionID, startArg, endArg)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 1 {
				absorbed = true
				return nil
			}
			var status, session string
			err = tx.QueryRow(ctx, `
SELECT id::text, status, coalesce(session_id::text, '') FROM onemem.consolidation_jobs
 WHERE tenant_id = $1 AND user_id = $2 AND kind = $3
   AND status IN ('queued', 'running')
 ORDER BY created_at DESC LIMIT 1
   FOR UPDATE`,
				scope.TenantID, scope.UserID, in.Kind).Scan(&jobID, &status, &session)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil // finished in between: retry the insert
			}
			if err != nil {
				return err
			}
			absorbed = true
			if in.SessionID == "" {
				// A window with no session cannot be extracted on its own; the
				// open job absorbs it exactly as before.
				return nil
			}
			if status == "queued" && session == in.SessionID {
				_, err := tx.Exec(ctx, `
UPDATE onemem.consolidation_jobs
   SET window_start = CASE WHEN window_start IS NULL OR $4::timestamptz IS NULL THEN NULL
                           ELSE least(window_start, $4::timestamptz) END,
       window_end   = CASE WHEN window_end IS NULL OR $5::timestamptz IS NULL THEN NULL
                           ELSE greatest(window_end, $5::timestamptz) END,
       trigger      = CASE WHEN $6 = 'session_end' THEN $6 ELSE trigger END
 WHERE tenant_id = $1 AND user_id = $2 AND id = $3 AND status = 'queued'`,
					scope.TenantID, scope.UserID, jobID, startArg, endArg, in.Trigger)
				return err
			}
			_, err = tx.Exec(ctx, `
INSERT INTO onemem.consolidation_followups AS f
  (tenant_id, user_id, kind, session_id, trigger, window_start, window_end)
VALUES ($1, $2, $3, $4::uuid, $5, $6, $7)
ON CONFLICT (tenant_id, user_id, kind, session_id) DO UPDATE
   SET window_start = CASE WHEN f.window_start IS NULL OR EXCLUDED.window_start IS NULL THEN NULL
                           ELSE least(f.window_start, EXCLUDED.window_start) END,
       window_end   = CASE WHEN f.window_end IS NULL OR EXCLUDED.window_end IS NULL THEN NULL
                           ELSE greatest(f.window_end, EXCLUDED.window_end) END,
       trigger      = CASE WHEN EXCLUDED.trigger = 'session_end' THEN EXCLUDED.trigger
                           ELSE f.trigger END,
       updated_at   = clock_timestamp()`,
				scope.TenantID, scope.UserID, in.Kind, in.SessionID, in.Trigger, startArg, endArg)
			return err
		})
		if err != nil {
			return "", err
		}
		if absorbed {
			return jobID, nil
		}
	}
	return "", domain.ErrNotFound
}

// ClaimJobs leases work across tenants. It is the one call with no scope: the
// function returns coordinates only, and the worker re-enters each tenant
// before it reads content. claim_jobs also retires exhausted leases and
// promotes parked follow-ups.
func (s *Store) ClaimJobs(ctx context.Context, owner, kind string, limit int, lease time.Duration) ([]domain.JobClaim, error) {
	if limit <= 0 {
		limit = 1
	}
	if lease <= 0 {
		lease = 5 * time.Minute
	}
	rows, err := s.pool.Query(ctx, `
SELECT job_id::text, tenant_id::text, user_id::text
  FROM onemem.claim_jobs($1, $2, $3, $4, $5)`,
		kind, limit, int(lease/time.Second), owner, domain.MaxJobAttempts)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.JobClaim
	for rows.Next() {
		var c domain.JobClaim
		if err := rows.Scan(&c.JobID, &c.TenantID, &c.UserID); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Job reads one job inside the tenant scope so a worker knows which window a
// claimed coordinate covers.
func (s *Store) Job(ctx context.Context, scope domain.Scope, jobID string) (domain.Job, error) {
	job := domain.Job{ID: jobID}
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		var session sql.NullString
		var start, end *time.Time
		err := tx.QueryRow(ctx, `
SELECT kind, trigger, coalesce(session_id::text, ''), status, window_start, window_end,
       attempts, stats, coalesce(error, '')
  FROM onemem.consolidation_jobs
 WHERE tenant_id = $1 AND user_id = $2 AND id = $3`,
			scope.TenantID, scope.UserID, jobID).Scan(
			&job.Kind, &job.Trigger, &session, &job.Status, &start,
			&end, &job.Attempts, &job.Stats, &job.Error)
		job.SessionID = session.String
		if start != nil {
			job.WindowStart = *start
		}
		if end != nil {
			job.WindowEnd = *end
		}
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Job{}, domain.ErrNotFound
	}
	return job, err
}

// FinishJob records the outcome of a job and releases its lease. It returns
// domain.ErrNotFound when owner no longer holds the lease: another worker has
// the job, and its outcome counts.
func (s *Store) FinishJob(ctx context.Context, scope domain.Scope, jobID, owner, status string, stats map[string]any, jobErr string) error {
	payload, err := json.Marshal(stats)
	if err != nil {
		return err
	}
	if stats == nil {
		payload = []byte("{}")
	}
	return s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE onemem.consolidation_jobs
   SET status = $4, stats = $5::jsonb, error = nullif($6, ''),
       lease_owner = NULL, lease_until = NULL, finished_at = now()
 WHERE tenant_id = $1 AND user_id = $2 AND id = $3 AND status = 'running' AND lease_owner = $7`,
			scope.TenantID, scope.UserID, jobID, status, payload, jobErr, owner)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return domain.ErrNotFound
		}
		return nil
	})
}

// RetryJob puts a failed job back in the queue behind its backoff. Like
// FinishJob it needs the lease.
func (s *Store) RetryJob(ctx context.Context, scope domain.Scope, jobID, owner string, notBefore time.Time, stats map[string]any, jobErr string) error {
	payload := []byte("{}")
	if stats != nil {
		b, err := json.Marshal(stats)
		if err != nil {
			return err
		}
		payload = b
	}
	return s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE onemem.consolidation_jobs
   SET status = 'queued', stats = $4::jsonb, error = nullif($5, ''),
       lease_owner = NULL, lease_until = NULL, next_attempt_at = $6
 WHERE tenant_id = $1 AND user_id = $2 AND id = $3 AND status = 'running' AND lease_owner = $7`,
			scope.TenantID, scope.UserID, jobID, payload, jobErr, notBefore.UTC(), owner)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return domain.ErrNotFound
		}
		return nil
	})
}

// TakeBudget charges tokens against a daily budget in one statement, so two
// workers cannot both observe room under the limit.
func (s *Store) TakeBudget(ctx context.Context, scope domain.Scope, capability string, day time.Time, tokens, budget int64) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `
SELECT onemem.take_budget($1::uuid, $2::uuid, $3, $4::date, $5, $6)`,
		scope.TenantID, scope.UserID, capability, day.UTC().Format("2006-01-02"), tokens, budget).Scan(&ok)
	return ok, err
}

// BudgetUsed reads the tokens already charged for one capability and day.
func (s *Store) BudgetUsed(ctx context.Context, scope domain.Scope, capability string, day time.Time) (int64, error) {
	var used int64
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
SELECT coalesce(tokens, 0) FROM onemem.model_usage
 WHERE tenant_id = $1 AND user_id = $2 AND capability = $3 AND day = $4::date`,
			scope.TenantID, scope.UserID, capability, day.UTC().Format("2006-01-02")).Scan(&used)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return used, err
}

// nullTime renders a zero time as NULL: a job with no window covers the whole
// session.
func nullTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}
