package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/fts"
)

var errDryRun = errors.New("dry run")

// Forget tombstones events and closes the facts derived from them in one
// tenant-scoped transaction. dryRun counts but rolls back.
func (s *Store) Forget(ctx context.Context, scope domain.Scope, sel domain.ForgetSelector, dryRun bool) (domain.ForgetResult, error) {
	if sel.SessionID == "" && len(sel.EventIDs) == 0 && len(sel.FactIDs) == 0 &&
		sel.Query == "" && sel.Before == nil {
		return domain.ForgetResult{}, fmt.Errorf("forget: empty selector")
	}
	set := 0
	if sel.SessionID != "" {
		set++
	}
	if len(sel.EventIDs) > 0 {
		set++
	}
	if len(sel.FactIDs) > 0 {
		set++
	}
	if sel.Query != "" {
		set++
	}
	if sel.Before != nil {
		set++
	}
	if set != 1 {
		return domain.ForgetResult{}, fmt.Errorf("forget: exactly one selector is required")
	}
	res := domain.ForgetResult{ReceiptID: uuid.Must(uuid.NewV7()).String()}
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		var tombstoned []string
		var err error
		switch {
		case sel.SessionID != "":
			tombstoned, err = redactWhere(ctx, tx, scope, "session_id::text = $3", sel.SessionID)
		case len(sel.EventIDs) > 0:
			tombstoned, err = redactWhere(ctx, tx, scope, "id::text = ANY($3::text[])", sel.EventIDs)
		}
		if err != nil {
			return err
		}
		res.Tombstones = len(tombstoned)

		// Semantic forget resolves matching facts first so the rest of the
		// pipeline can treat them exactly like an id selector.
		factIDs := sel.FactIDs
		if sel.Query != "" {
			factIDs, err = queryFactIDs(ctx, tx, scope, sel.Query, forgetQueryLimit)
			if err != nil {
				return err
			}
			// The journal rows that produced the facts carry the same statement,
			// so they are redacted too.
			var sourceIDs []string
			sourceIDs, err = queryFactSourceEvents(ctx, tx, scope, factIDs)
			if err != nil {
				return err
			}
			if len(sourceIDs) > 0 {
				redacted, err := redactWhere(ctx, tx, scope, "id::text = ANY($3::text[])", sourceIDs)
				if err != nil {
					return err
				}
				tombstoned = append(tombstoned, redacted...)
				res.Tombstones = len(tombstoned)
			}
		}

		var closed int64
		switch {
		case sel.Before != nil:
			tag, err := tx.Exec(ctx, `
				UPDATE onemem.memory_facts
				   SET valid_to = coalesce(valid_to, GREATEST(now(), valid_from + interval '1 microsecond')),
				       tx_to = GREATEST(now(), tx_from + interval '1 microsecond'), updated_at = now()
				 WHERE tenant_id = $1 AND user_id = $2
				   AND valid_to IS NULL AND tx_to IS NULL
				   AND created_at < $3
				   AND coalesce(privacy->>'retention_class', '') <> 'legal_hold'`,
				scope.TenantID, scope.UserID, *sel.Before)
			if err != nil {
				return fmt.Errorf("close facts: %w", err)
			}
			closed = tag.RowsAffected()
		case len(factIDs) > 0:
			tag, err := tx.Exec(ctx, `
				UPDATE onemem.memory_facts
				   SET valid_to = coalesce(valid_to, GREATEST(now(), valid_from + interval '1 microsecond')),
				       tx_to = GREATEST(now(), tx_from + interval '1 microsecond'), updated_at = now()
				 WHERE tenant_id = $1 AND user_id = $2
				   AND valid_to IS NULL AND tx_to IS NULL
				   AND id::text = ANY($3::text[])`,
				scope.TenantID, scope.UserID, factIDs)
			if err != nil {
				return fmt.Errorf("close facts: %w", err)
			}
			closed = tag.RowsAffected()
		case sel.SessionID != "":
			tag, err := tx.Exec(ctx, `
				UPDATE onemem.memory_facts
				   SET valid_to = coalesce(valid_to, GREATEST(now(), valid_from + interval '1 microsecond')),
				       tx_to = GREATEST(now(), tx_from + interval '1 microsecond'), updated_at = now()
				 WHERE tenant_id = $1 AND user_id = $2
				   AND valid_to IS NULL AND tx_to IS NULL
				   AND source_event_ids && ARRAY(
				       SELECT id FROM onemem.events WHERE tenant_id = $1 AND session_id::text = $3)`,
				scope.TenantID, scope.UserID, sel.SessionID)
			if err != nil {
				return fmt.Errorf("close facts: %w", err)
			}
			closed = tag.RowsAffected()
		case len(tombstoned) > 0:
			tag, err := tx.Exec(ctx, `
				UPDATE onemem.memory_facts
				   SET valid_to = coalesce(valid_to, GREATEST(now(), valid_from + interval '1 microsecond')),
				       tx_to = GREATEST(now(), tx_from + interval '1 microsecond'), updated_at = now()
				 WHERE tenant_id = $1 AND user_id = $2
				   AND valid_to IS NULL AND tx_to IS NULL
				   AND source_event_ids && ARRAY(SELECT unnest($3::text[])::uuid)`,
				scope.TenantID, scope.UserID, tombstoned)
			if err != nil {
				return fmt.Errorf("close facts: %w", err)
			}
			closed = tag.RowsAffected()
		}
		res.FactsClosed = int(closed)

		// Facts keep their validity history but lose the content: a closed fact
		// is still a row so provenance counters stay honest, and the statement
		// and vector are what could leak the forgotten text.
		factPred, factArg := forgetFactPredicate(sel, factIDs, tombstoned)
		tag, err := tx.Exec(ctx, `
			UPDATE onemem.memory_facts
			   SET statement = '[REDACTED]',
			       embedding = NULL,
			       embedding_model = NULL,
			       extra = '{}'::jsonb,
			       privacy = coalesce(privacy, '{}'::jsonb) ||
			                 jsonb_build_object('redacted', true, 'redacted_at', now()),
			       updated_at = now()
			 WHERE tenant_id = $1 AND user_id = $2 AND `+factPred+`
			   AND (statement IS DISTINCT FROM '[REDACTED]' OR embedding IS NOT NULL)`,
			scope.TenantID, scope.UserID, factArg)
		if err != nil {
			return fmt.Errorf("redact facts: %w", err)
		}
		res.Derived += int(tag.RowsAffected())
		if err := pruneRedactedEntities(ctx, tx, scope.TenantID); err != nil {
			return fmt.Errorf("prune entities: %w", err)
		}

		// Candidates are proposals derived from events; deleting them is safe
		// because they are not part of the journal.
		candPred, candArg := forgetCandidatePredicate(sel, factIDs, tombstoned)
		tag, err = tx.Exec(ctx, `
			DELETE FROM onemem.memory_candidates
			 WHERE tenant_id = $1 AND user_id = $2 AND `+candPred,
			scope.TenantID, scope.UserID, candArg)
		if err != nil {
			return fmt.Errorf("delete candidates: %w", err)
		}
		res.Candidates = int(tag.RowsAffected())

		// Episodes quote the goal and the actions of the forgotten turns.
		nEpisodes, err := forgetEpisodes(ctx, tx, scope, sel, tombstoned)
		if err != nil {
			return err
		}
		res.Derived += nEpisodes

		if dryRun {
			return errDryRun
		}
		if res.Tombstones > 0 || res.FactsClosed > 0 {
			if _, err := tx.Exec(ctx,
				`UPDATE onemem.users SET epoch_hot = epoch_hot + 1, updated_at = now()
				  WHERE tenant_id = $1 AND id = $2`, scope.TenantID, scope.UserID); err != nil {
				return fmt.Errorf("bump epoch_hot: %w", err)
			}
		}
		targetID := sel.SessionID
		if targetID == "" && len(sel.EventIDs) > 0 {
			targetID = sel.EventIDs[0]
		}
		if targetID == "" && len(sel.FactIDs) > 0 {
			targetID = sel.FactIDs[0]
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO onemem.forget_requests (id, tenant_id, user_id, scope, target_id, reason, status, report, completed_at)
			VALUES ($1,$2,$3,$4,nullif($5,'')::uuid,$6,'done',$7,now())`,
			res.ReceiptID, scope.TenantID, scope.UserID, forgetScope(sel), targetID, "api forget",
			map[string]any{"tombstones": res.Tombstones, "facts_closed": res.FactsClosed,
				"candidates": res.Candidates, "derived": res.Derived}); err != nil {
			return fmt.Errorf("insert forget_request: %w", err)
		}
		return insertAuditTx(ctx, tx, scope, "memory.forget", "forget_request", res.ReceiptID,
			map[string]any{"tombstones": res.Tombstones, "facts_closed": res.FactsClosed,
				"candidates": res.Candidates, "derived": res.Derived, "scope": forgetScope(sel)})
	})
	if errors.Is(err, errDryRun) {
		return res, nil
	}
	return res, err
}

func forgetScope(sel domain.ForgetSelector) string {
	switch {
	case sel.SessionID != "":
		return "session"
	case sel.Query != "":
		return "query"
	case sel.Before != nil:
		return "before"
	case len(sel.FactIDs) > 0:
		return "fact"
	default:
		return "event"
	}
}

// forgetQueryLimit bounds how many facts one semantic forget may resolve. A
// broader selector should be narrowed instead of deleting an unbounded set in
// one transaction.
const forgetQueryLimit = 10000

// queryFactIDs resolves a semantic selector against the current fact index.
func queryFactIDs(ctx context.Context, tx pgx.Tx, scope domain.Scope, query string, limit int) ([]string, error) {
	terms := fts.Terms(query)
	if len(terms) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `
		SELECT id::text FROM onemem.memory_facts
		 WHERE tenant_id = $1 AND user_id = $2
		   AND valid_to IS NULL AND tx_to IS NULL
		   AND (statement_tsv @@ to_tsquery('simple', $3)
		        OR position(lower($5) in lower(statement)) > 0)
		 ORDER BY created_at DESC
		 LIMIT $4`, scope.TenantID, scope.UserID, fts.PGQuery(terms, false), limit, query)
	if err != nil {
		return nil, fmt.Errorf("resolve forget query: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// queryFactSourceEvents returns the journal events that produced the facts a
// semantic selector matched, so their content can be redacted as well.
func queryFactSourceEvents(ctx context.Context, tx pgx.Tx, scope domain.Scope, factIDs []string) ([]string, error) {
	if len(factIDs) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `
		SELECT DISTINCT unnest(source_event_ids)::text FROM onemem.memory_facts
		 WHERE tenant_id = $1 AND user_id = $2 AND id::text = ANY($3::text[])`,
		scope.TenantID, scope.UserID, factIDs)
	if err != nil {
		return nil, fmt.Errorf("resolve forget sources: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func forgetFactPredicate(sel domain.ForgetSelector, factIDs, tombstoned []string) (string, any) {
	switch {
	case sel.Before != nil:
		return `created_at < $3 AND coalesce(privacy->>'retention_class', '') <> 'legal_hold'`, *sel.Before
	case len(factIDs) > 0:
		return `id::text = ANY($3::text[])`, factIDs
	case sel.SessionID != "":
		return `source_event_ids && ARRAY(SELECT id FROM onemem.events WHERE tenant_id = $1 AND session_id::text = $3)`, sel.SessionID
	default:
		return `source_event_ids && ARRAY(SELECT unnest($3::text[])::uuid)`, tombstoned
	}
}

func forgetCandidatePredicate(sel domain.ForgetSelector, factIDs, tombstoned []string) (string, any) {
	switch {
	case sel.Before != nil:
		return `created_at < $3`, *sel.Before
	case len(factIDs) > 0:
		// A candidate for a forgotten fact is matched through the fact's source
		// events, which the caller resolves before this runs.
		return `source_event_ids && ARRAY(
			SELECT unnest(source_event_ids) FROM onemem.memory_facts
			 WHERE tenant_id = $1 AND user_id = $2 AND id::text = ANY($3::text[]))`, factIDs
	case sel.SessionID != "":
		return `source_event_ids && ARRAY(SELECT id FROM onemem.events WHERE tenant_id = $1 AND session_id::text = $3)`, sel.SessionID
	default:
		return `source_event_ids && ARRAY(SELECT unnest($3::text[])::uuid)`, tombstoned
	}
}

func redactWhere(ctx context.Context, tx pgx.Tx, scope domain.Scope, where string, arg any) ([]string, error) {
	// Events are append-only and the application role may only update the
	// content columns directly, so the payload scrub runs through a definer
	// function that keeps the same tenant/user predicate.
	selectQ := `SELECT id::text FROM onemem.events
	             WHERE tenant_id = $1 AND user_id = $2 AND ` + where + `
	               AND (content IS DISTINCT FROM '[REDACTED]' OR tool IS NOT NULL OR note IS NOT NULL
	                    OR decision IS NOT NULL OR extra IS DISTINCT FROM '{}'::jsonb)`
	rows, err := tx.Query(ctx, selectQ, scope.TenantID, scope.UserID, arg)
	if err != nil {
		return nil, fmt.Errorf("select tombstone events: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, nil
	}

	redacted, err := tx.Query(ctx,
		`SELECT r::text FROM onemem.redact_events($1::uuid, $2::uuid, $3::uuid[]) AS r`,
		scope.TenantID, scope.UserID, ids)
	if err != nil {
		return nil, fmt.Errorf("tombstone events: %w", err)
	}
	defer redacted.Close()
	var out []string
	for redacted.Next() {
		var id string
		if err := redacted.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, redacted.Err()
}

// MaxCompactionGeneration returns the highest summary generation for a session.
func (s *Store) MaxCompactionGeneration(ctx context.Context, scope domain.Scope, sessionID string) (int, error) {
	var gen int
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT coalesce(max((compaction->>'generation')::int), 0)
			  FROM onemem.events
			 WHERE tenant_id = $1 AND user_id = $2 AND session_id::text = $3
			   AND kind = 'compaction' AND compaction->>'phase' = 'post'`,
			scope.TenantID, scope.UserID, sessionID).Scan(&gen)
	})
	return gen, err
}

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
