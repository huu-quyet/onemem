package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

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

// InsertCandidate stores one proposal and reports whether it was new. The unique
// index on (tenant, user, dedupe_key) covers every status, so a retried window,
// a crashed worker and a second worker all collapse onto the first row.
func (s *Store) InsertCandidate(ctx context.Context, scope domain.Scope, in domain.CandidateInput) (bool, error) {
	payload := in.Payload
	if len(payload) == 0 {
		payload = []byte("{}")
	}
	sources := in.SourceEventIDs
	if sources == nil {
		sources = []string{}
	}
	var created bool
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		// A worker reads its window, then writes: a forget that lands in between
		// must not leave the forgotten statement waiting in the review queue.
		forgotten, err := sourcesForgotten(ctx, tx, scope, sources)
		if err != nil {
			return err
		}
		if forgotten {
			return domain.ErrForgottenSource
		}
		tag, err := tx.Exec(ctx, `
INSERT INTO onemem.memory_candidates
  (id, tenant_id, user_id, session_id, proposed_kind, payload, confidence,
   dedupe_key, prompt_version, model, source_event_ids)
VALUES ($1, $2, $3, nullif($4, '')::uuid, $5, $6::jsonb, $7, $8,
        nullif($9, ''), nullif($10, ''), $11::text[]::uuid[])
ON CONFLICT (tenant_id, user_id, dedupe_key) DO NOTHING`,
			event.NewUUIDv7(), scope.TenantID, scope.UserID, in.SessionID, in.Kind,
			payload, in.Confidence, in.DedupeKey, in.PromptVersion, in.Model,
			sources)
		if err != nil {
			return err
		}
		created = tag.RowsAffected() == 1
		return nil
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
 ORDER BY created_at DESC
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
// OutcomeDuplicate without touching a fact.
func (s *Store) AcceptCandidate(ctx context.Context, scope domain.Scope, id string, in domain.FactInput) (domain.ConsolidationResult, error) {
	res := domain.ConsolidationResult{CandidateID: id}
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		var (
			status  string
			sources []string
		)
		err := tx.QueryRow(ctx, `
SELECT status, source_event_ids::text[]
  FROM onemem.memory_candidates
 WHERE tenant_id = $1 AND user_id = $2 AND id = $3
   FOR UPDATE`, scope.TenantID, scope.UserID, id).Scan(&status, &sources)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrNotFound
		}
		if err != nil {
			return err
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

		if err := s.guardForgotten(ctx, tx, scope, id, sources); err != nil {
			return err
		}

		outcome, factID, superseded, err := s.applyFact(ctx, tx, scope, id, in, sources)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
UPDATE onemem.memory_candidates
   SET status = 'accepted', reviewed_at = now(), updated_at = now()
 WHERE tenant_id = $1 AND user_id = $2 AND id = $3`,
			scope.TenantID, scope.UserID, id); err != nil {
			return err
		}
		if err := bumpEpoch(ctx, tx, scope, "epoch_hot", 1); err != nil {
			return err
		}
		res.Outcome, res.FactID, res.SupersededID = outcome, factID, superseded
		return nil
	})
	return res, err
}

// guardForgotten refuses to accept a candidate whose provenance was erased
// while it waited. The candidate is consumed rather than left pending: the text
// it would produce came from an event the user asked to forget.
func (s *Store) guardForgotten(ctx context.Context, tx pgx.Tx, scope domain.Scope, id string, sources []string) error {
	forgotten, err := sourcesForgotten(ctx, tx, scope, sources)
	if err != nil || !forgotten {
		return err
	}
	if _, err := tx.Exec(ctx, `
UPDATE onemem.memory_candidates
   SET status = 'rejected', reviewed_at = now(), updated_at = now()
 WHERE tenant_id = $1 AND user_id = $2 AND id = $3`,
		scope.TenantID, scope.UserID, id); err != nil {
		return err
	}
	return domain.ErrForgottenSource
}

// sourcesForgotten reports whether any of the events is missing from the user's
// journal or was redacted. No sources means nothing to check. A malformed id
// cannot name a live event, so it counts as missing instead of failing the
// uuid cast.
func sourcesForgotten(ctx context.Context, tx pgx.Tx, scope domain.Scope, sources []string) (bool, error) {
	if len(sources) == 0 {
		return false, nil
	}
	valid := make([]string, 0, len(sources))
	for _, id := range sources {
		if domain.IsUUID(id) {
			valid = append(valid, id)
		}
	}
	want := distinctCount(sources)
	if len(valid) == 0 {
		return want > 0, nil
	}
	var live, redacted int
	if err := tx.QueryRow(ctx, `
SELECT count(*), count(*) FILTER (WHERE content = '[REDACTED]')
  FROM onemem.events
 WHERE tenant_id = $1 AND user_id = $2 AND id = ANY($3::text[]::uuid[])`,
		scope.TenantID, scope.UserID, valid).Scan(&live, &redacted); err != nil {
		return false, err
	}
	return redacted > 0 || live != want, nil
}

// applyFact writes one fact under the memory-model rules: a live fact with the
// same statement is strengthened (rule 1), a live fact with the same
// subject/predicate and another object is closed and superseded (rule 2), and
// anything else is inserted.
func (s *Store) applyFact(ctx context.Context, tx pgx.Tx, scope domain.Scope, candidateID string, in domain.FactInput, sources []string) (outcome, factID, supersededID string, err error) {
	statement := strings.TrimSpace(in.Statement)
	if statement == "" {
		return "", "", "", errors.New("store: candidate has an empty statement")
	}
	kind := in.Kind
	if kind == "" {
		kind = "fact"
	}
	validFrom := in.ValidFrom
	if validFrom.IsZero() {
		validFrom = time.Now().UTC()
	}
	sources = appendEvents(sources, in.SourceEventIDs)
	if sources == nil {
		sources = []string{}
	}

	// A fact proposed from turns inside one project is a project fact. Merge
	// and supersede stay inside that scope: a project cannot strengthen or close
	// another project's fact, nor a user-wide one.
	key, err := sourceScopeKey(ctx, tx, scope, sources)
	if err != nil {
		return "", "", "", err
	}
	rowScope, rowKey := domain.RowScope(key)

	var (
		existingID   string
		existingConf float64
		existingSrc  []string
	)
	err = tx.QueryRow(ctx, `
SELECT id::text, confidence, source_event_ids::text[]
  FROM onemem.memory_facts
 WHERE tenant_id = $1 AND user_id = $2 AND kind = $3 AND statement = $4
   AND scope = $5 AND scope_key = $6
   AND valid_to IS NULL AND tx_to IS NULL
 LIMIT 1`, scope.TenantID, scope.UserID, kind, statement, rowScope, rowKey).
		Scan(&existingID, &existingConf, &existingSrc)
	switch {
	case err == nil:
		merged := appendEvents(existingSrc, sources)
		conf := domain.ReinforceConfidence(existingConf, in.Confidence, domain.NewEvidence(existingSrc, sources), in.ReinforceRate)
		if _, err := tx.Exec(ctx, `
UPDATE onemem.memory_facts
   SET confidence = $3::real,
       source_event_ids = $4::text[]::uuid[],
       updated_at = now()
 WHERE tenant_id = $1 AND user_id = $2 AND id = $5`,
			scope.TenantID, scope.UserID, conf, merged, existingID); err != nil {
			return "", "", "", err
		}
		return domain.OutcomeMerged, existingID, "", nil
	case !errors.Is(err, pgx.ErrNoRows):
		return "", "", "", err
	}

	// Contradiction: same subject and predicate, different object, still live.
	if in.Subject != "" && in.Predicate != "" {
		rows, err := tx.Query(ctx, `
SELECT id::text
  FROM onemem.memory_facts
 WHERE tenant_id = $1 AND user_id = $2 AND subject = $3 AND predicate = $4
   AND coalesce(object, '') <> $5
   AND scope = $6 AND scope_key = $7
   AND valid_to IS NULL AND tx_to IS NULL
 ORDER BY valid_from DESC`, scope.TenantID, scope.UserID, in.Subject, in.Predicate, in.Object,
			rowScope, rowKey)
		if err != nil {
			return "", "", "", err
		}
		var olds []string
		for rows.Next() {
			var oldID string
			if err := rows.Scan(&oldID); err != nil {
				rows.Close()
				return "", "", "", err
			}
			olds = append(olds, oldID)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return "", "", "", err
		}
		for _, oldID := range olds {
			// valid_to must be strictly after valid_from, so a same-instant
			// replacement closes the old fact one microsecond later.
			if _, err := tx.Exec(ctx, `
UPDATE onemem.memory_facts
   SET valid_to = GREATEST($4::timestamptz, valid_from + interval '1 microsecond'),
       tx_to = GREATEST(now(), tx_from + interval '1 microsecond'),
       updated_at = now()
 WHERE tenant_id = $1 AND user_id = $2 AND id = $3
   AND valid_to IS NULL AND tx_to IS NULL`,
				scope.TenantID, scope.UserID, oldID, validFrom); err != nil {
				return "", "", "", err
			}
		}
		if len(olds) > 0 {
			supersededID = olds[0]
		}
	}

	newID := event.NewUUIDv7()
	extra, err := factExtra(in, candidateID)
	if err != nil {
		return "", "", "", err
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO onemem.memory_facts
  (id, tenant_id, user_id, scope, scope_key, kind, subject, predicate, object, statement,
   confidence, valid_from, supersedes_id, source_event_ids, extra)
VALUES ($1, $2, $3, $14, $15, $4, nullif($5, ''), nullif($6, ''), nullif($7, ''),
        $8, $9, $10, nullif($11, '')::uuid, $12::text[]::uuid[], $13::jsonb)`,
		newID, scope.TenantID, scope.UserID, kind, in.Subject, in.Predicate,
		in.Object, statement, in.Confidence, validFrom, supersededID, sources, extra,
		rowScope, rowKey); err != nil {
		return "", "", "", err
	}
	if err := linkFactEntities(ctx, tx, scope, newID, in); err != nil {
		return "", "", "", err
	}
	if supersededID != "" {
		return domain.OutcomeSuperseded, newID, supersededID, nil
	}
	return domain.OutcomeInserted, newID, "", nil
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

// factExtra records the extractor provenance on the fact itself, so a later
// prompt change can be traced against the memories it produced.
func factExtra(in domain.FactInput, candidateID string) ([]byte, error) {
	extra := map[string]any{}
	if in.PromptVersion != "" {
		extra["prompt_version"] = in.PromptVersion
	}
	if in.Model != "" {
		extra["model"] = in.Model
	}
	if candidateID != "" {
		extra["candidate_id"] = candidateID
	}
	return jsonPayload(extra)
}

func jsonPayload(v map[string]any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("store: marshal payload: %w", err)
	}
	return b, nil
}

// appendEvents merges provenance without duplicates, bounded by the fact
// column limit.
func appendEvents(dst, extra []string) []string {
	// Never nil: a nil slice is sent as NULL and source_event_ids is NOT NULL.
	out := append([]string{}, dst...)
	for _, id := range extra {
		out = appendUnique(out, id, 128)
	}
	return out
}

func distinctCount(ids []string) int {
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		seen[id] = struct{}{}
	}
	return len(seen)
}
