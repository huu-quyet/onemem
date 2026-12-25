package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
)

const candidateColumns = `id::text, tenant_id::text, user_id::text,
	coalesce(session_id::text, ''), proposed_kind, payload, confidence,
	dedupe_key, status, coalesce(prompt_version, ''), coalesce(model, ''),
	source_event_ids::text[], created_at, reviewed_at`

func scanCandidate(row pgx.Row) (domain.Candidate, error) {
	var c domain.Candidate
	err := row.Scan(&c.ID, &c.TenantID, &c.UserID, &c.SessionID, &c.Kind,
		&c.Payload, &c.Confidence, &c.DedupeKey, &c.Status, &c.PromptVersion,
		&c.Model, &c.SourceEventIDs, &c.CreatedAt, &c.ReviewedAt)
	return c, err
}

// InsertCandidate stores one proposal and reports whether it was new. A
// statement has at most one pending proposal, so a retried window, a crashed
// worker and a second worker collapse onto one row, which collects their
// sources. A statement that was already accepted is proposed again only by
// events it did not cite yet: that is how a fact that was replaced can become
// true again. A statement the user rejected stays rejected.
func (s *Store) InsertCandidate(ctx context.Context, scope domain.Scope, in domain.CandidateInput) (bool, error) {
	payload := in.Payload
	if len(payload) == 0 {
		payload = []byte("{}")
	}
	sources := textArray(in.SourceEventIDs)
	var created bool
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		// A worker reads its window, then writes: a forget that lands in between
		// must not leave the forgotten statement waiting in the review queue.
		src, err := lockEvidence(ctx, tx, scope, sources)
		if err != nil {
			return err
		}
		if src.forgotten() {
			return domain.ErrForgottenSource
		}
		var settled bool
		if err := tx.QueryRow(ctx, `
SELECT coalesce(bool_or(status = 'rejected'), false)
       OR (count(*) > 0 AND NOT EXISTS (
             SELECT unnest($4::text[]::uuid[])
             EXCEPT
             SELECT unnest(source_event_ids) FROM onemem.memory_candidates
              WHERE tenant_id = $1 AND user_id = $2 AND dedupe_key = $3 AND status <> 'pending'))
  FROM onemem.memory_candidates
 WHERE tenant_id = $1 AND user_id = $2 AND dedupe_key = $3 AND status <> 'pending'`,
			scope.TenantID, scope.UserID, in.DedupeKey, sources).Scan(&settled); err != nil {
			return err
		}
		if settled {
			return nil
		}
		return tx.QueryRow(ctx, `
INSERT INTO onemem.memory_candidates AS c
  (id, tenant_id, user_id, session_id, proposed_kind, payload, confidence,
   dedupe_key, prompt_version, model, source_event_ids)
VALUES ($1, $2, $3, nullif($4, '')::uuid, $5, $6::jsonb, $7, $8,
        nullif($9, ''), nullif($10, ''), $11::text[]::uuid[])
ON CONFLICT (tenant_id, user_id, dedupe_key) WHERE status = 'pending' DO UPDATE
   SET source_event_ids = ARRAY(
         SELECT DISTINCT id FROM unnest(c.source_event_ids || excluded.source_event_ids) AS id LIMIT 128),
       updated_at = now()
RETURNING xmax = 0`,
			event.NewUUIDv7(), scope.TenantID, scope.UserID, in.SessionID, in.Kind,
			payload, in.Confidence, in.DedupeKey, in.PromptVersion, in.Model,
			sources).Scan(&created)
	})
	return created, err
}

// Candidates lists proposals for review, newest first.
func (s *Store) Candidates(ctx context.Context, scope domain.Scope, status string, limit int) ([]domain.Candidate, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	var out []domain.Candidate
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT `+candidateColumns+`
  FROM onemem.memory_candidates
 WHERE tenant_id = $1 AND user_id = $2
   AND ($3 = '' OR status = $3)
 ORDER BY created_at DESC, payload->>'statement', id
 LIMIT $4`, scope.TenantID, scope.UserID, status, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			c, err := scanCandidate(rows)
			if err != nil {
				return err
			}
			out = append(out, c)
		}
		return rows.Err()
	})
	return out, err
}

// CandidateByID reads one proposal inside the tenant scope.
func (s *Store) CandidateByID(ctx context.Context, scope domain.Scope, id string) (domain.Candidate, error) {
	var c domain.Candidate
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
SELECT `+candidateColumns+`
  FROM onemem.memory_candidates
 WHERE tenant_id = $1 AND user_id = $2 AND id = $3`, scope.TenantID, scope.UserID, id)
		got, err := scanCandidate(row)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrNotFound
		}
		if err != nil {
			return err
		}
		c = got
		return nil
	})
	return c, err
}

// AcceptCandidate applies a proposal as a fact. Everything happens in one
// transaction: the forget re-check, the merge or supersession, the candidate
// status and the epoch bump. A second accept of the same candidate returns
// OutcomeDuplicate without touching a fact. A candidate whose source was
// forgotten while it waited is rejected and reported as ErrForgottenSource.
func (s *Store) AcceptCandidate(ctx context.Context, scope domain.Scope, id string, in domain.FactInput) (domain.ConsolidationResult, error) {
	res := domain.ConsolidationResult{CandidateID: id}
	forgotten := false
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		_, cited, err := candidateState(ctx, tx, scope, id, false)
		if err != nil {
			return err
		}
		src, err := lockEvidence(ctx, tx, scope, mergeSources(cited, in.SourceEventIDs))
		if err != nil {
			return err
		}
		now, err := lockUser(ctx, tx, scope)
		if err != nil {
			return err
		}
		status, sources, err := candidateState(ctx, tx, scope, id, true)
		if err != nil {
			return err
		}
		if len(sources) != len(cited) {
			// Another window added its sources between the two reads.
			if src, err = lockEvidence(ctx, tx, scope, mergeSources(sources, in.SourceEventIDs)); err != nil {
				return err
			}
		}
		switch status {
		case "accepted":
			// A retry after a crash between the fact write and the receipt.
			res.Outcome = domain.OutcomeDuplicate
			return nil
		case "pending":
		default:
			return domain.ErrBadCandidateState
		}
		if src.forgotten() {
			// Committed, unlike an error: the text it would produce was erased,
			// so it must not come back to the review queue.
			forgotten = true
			return setCandidateStatus(ctx, tx, scope, id, "rejected")
		}

		written, err := writeFact(ctx, tx, scope, in, src, mergeSources(sources, in.SourceEventIDs), id, now)
		if err != nil {
			return err
		}
		if err := setCandidateStatus(ctx, tx, scope, id, "accepted"); err != nil {
			return err
		}
		if err := bumpEpoch(ctx, tx, scope, "epoch_hot", 1); err != nil {
			return err
		}
		res.Outcome, res.FactID, res.SupersededID = written.outcome, written.id, written.supersededID
		return nil
	})
	if err == nil && forgotten {
		err = domain.ErrForgottenSource
	}
	return res, err
}

func candidateState(ctx context.Context, tx pgx.Tx, scope domain.Scope, id string, lock bool) (status string, sources []string, err error) {
	query := `
SELECT status, source_event_ids::text[]
  FROM onemem.memory_candidates
 WHERE tenant_id = $1 AND user_id = $2 AND id = $3`
	if lock {
		query += ` FOR UPDATE`
	}
	err = tx.QueryRow(ctx, query, scope.TenantID, scope.UserID, id).Scan(&status, &sources)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, domain.ErrNotFound
	}
	return status, sources, err
}

func setCandidateStatus(ctx context.Context, tx pgx.Tx, scope domain.Scope, id, status string) error {
	_, err := tx.Exec(ctx, `
UPDATE onemem.memory_candidates
   SET status = $4, reviewed_at = now(), updated_at = now()
 WHERE tenant_id = $1 AND user_id = $2 AND id = $3`, scope.TenantID, scope.UserID, id, status)
	return err
}

// RejectCandidate closes a pending proposal and records why.
func (s *Store) RejectCandidate(ctx context.Context, scope domain.Scope, id, reason string) error {
	return s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		var status string
		err := tx.QueryRow(ctx, `
SELECT status FROM onemem.memory_candidates
 WHERE tenant_id = $1 AND user_id = $2 AND id = $3
   FOR UPDATE`, scope.TenantID, scope.UserID, id).Scan(&status)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrNotFound
		}
		if err != nil {
			return err
		}
		if status != "pending" {
			return domain.ErrBadCandidateState
		}
		stats, err := jsonPayload(map[string]any{"reason": reason})
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
UPDATE onemem.memory_candidates
   SET status = 'rejected', reviewed_at = now(), updated_at = now(),
       payload = $4::jsonb
 WHERE tenant_id = $1 AND user_id = $2 AND id = $3`,
			scope.TenantID, scope.UserID, id, stats)
		return err
	})
}

func jsonPayload(v map[string]any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("store: marshal payload: %w", err)
	}
	return b, nil
}

func distinctCount(ids []string) int {
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		seen[id] = struct{}{}
	}
	return len(seen)
}
