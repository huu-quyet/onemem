package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
)

// tracePurgeBatch bounds the old traces one write removes.
const tracePurgeBatch = 1000

// SaveRecallTraces stores the traces of one tenant and removes a batch of those
// older than keep. The purge rides on the write because only a tenant that
// recalls adds traces.
func (s *Store) SaveRecallTraces(ctx context.Context, tenantID string, traces []domain.RecallTrace, keep time.Duration) error {
	return s.withTenant(ctx, domain.Scope{TenantID: tenantID}, func(tx pgx.Tx) error {
		batch := &pgx.Batch{}
		for _, t := range traces {
			items, err := json.Marshal(append([]domain.TracedItem{}, t.Items...))
			if err != nil {
				return err
			}
			batch.Queue(`
				INSERT INTO onemem.recall_traces
				  (id, tenant_id, user_id, agent_id, session_id, scope_key, kinds, items, source_event_ids,
				   cache, policy_version, index_version, degraded, latency_ms, created_at, turn_id, run_id)
				VALUES ($1, $2, $3, $4, $5, $6, coalesce($7::text[], '{}'), $8::jsonb, coalesce($9::text[], '{}')::uuid[],
				        $10, $11, $12, coalesce($13::text[], '{}'), $14, $15, $16, $17)`,
				t.ID, tenantID, t.UserID, t.AgentID, t.SessionID, t.ScopeKey, t.Kinds, string(items), t.SourceEventIDs,
				t.Cache, t.PolicyVersion, t.IndexVersion, t.Degraded, float64(t.Latency.Microseconds())/1000, t.CreatedAt, t.TurnID, t.RunID)
		}
		batch.Queue(`
			DELETE FROM onemem.recall_traces WHERE tenant_id = $1 AND id IN (
			  SELECT id FROM onemem.recall_traces
			   WHERE tenant_id = $1 AND created_at < now() - $2::interval
			   ORDER BY created_at LIMIT $3)`, tenantID, intervalArg(keep), tracePurgeBatch)
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			return fmt.Errorf("save recall traces: %w", err)
		}
		return nil
	})
}

const traceSelect = `
	SELECT t.id::text, t.user_id::text, t.agent_id, t.session_id, t.turn_id, t.run_id, t.scope_key, t.kinds, t.items, t.cache,
	       t.policy_version, t.index_version, t.degraded, t.latency_ms, t.created_at,
	       coalesce((SELECT jsonb_agg(jsonb_build_object('ItemID', f.item_id, 'Verdict', f.verdict, 'CreatedAt', f.created_at)
	                                  ORDER BY f.created_at, f.item_id)
	                   FROM onemem.recall_feedback f
	                  WHERE f.tenant_id = t.tenant_id AND f.trace_id = t.id), '[]')
	  FROM onemem.recall_traces t
	 WHERE t.tenant_id = $1 AND t.user_id = $2`

// RecallTraces returns the user's traces with their feedback, newest first. The
// ids are UUIDv7, so they order by time.
func (s *Store) RecallTraces(ctx context.Context, scope domain.Scope, q domain.RecallTraceQuery) ([]domain.RecallTrace, error) {
	limit := q.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var out []domain.RecallTrace
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, traceSelect+`
			   AND ($3 = '' OR t.session_id = $3)
			   AND ($4 = '' OR t.agent_id = $4)
			   AND ($5 = '' OR t.id < nullif($5, '')::uuid)
			   AND ($7 = '' OR t.turn_id = $7)
			   AND ($8 = '' OR t.run_id = $8)
			 ORDER BY t.id DESC
			 LIMIT $6`, scope.TenantID, scope.UserID, q.SessionID, q.AgentID, q.Before, limit, q.TurnID, q.RunID)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, scanTrace)
		return err
	})
	return out, err
}

// RecallTrace returns one trace of the user, or ErrNotFound.
func (s *Store) RecallTrace(ctx context.Context, scope domain.Scope, id string) (domain.RecallTrace, error) {
	var out domain.RecallTrace
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, traceSelect+` AND t.id = $3::uuid`, scope.TenantID, scope.UserID, id)
		if err != nil {
			return err
		}
		out, err = pgx.CollectExactlyOneRow(rows, scanTrace)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrNotFound
		}
		return err
	})
	return out, err
}

func scanTrace(row pgx.CollectableRow) (domain.RecallTrace, error) {
	var (
		t               domain.RecallTrace
		items, feedback []byte
		latencyMS       float64
	)
	if err := row.Scan(&t.ID, &t.UserID, &t.AgentID, &t.SessionID, &t.TurnID, &t.RunID, &t.ScopeKey, &t.Kinds, &items, &t.Cache,
		&t.PolicyVersion, &t.IndexVersion, &t.Degraded, &latencyMS, &t.CreatedAt, &feedback); err != nil {
		return t, err
	}
	t.Latency = time.Duration(latencyMS * float64(time.Millisecond))
	if err := json.Unmarshal(items, &t.Items); err != nil {
		return t, err
	}
	return t, json.Unmarshal(feedback, &t.Feedback)
}

// SaveRecallFeedback records one verdict on the named items of a trace, or on the
// whole answer when itemIDs is empty. A second verdict replaces the first.
func (s *Store) SaveRecallFeedback(ctx context.Context, scope domain.Scope, traceID string, itemIDs []string, verdict string) error {
	return s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		var known []string
		err := tx.QueryRow(ctx, `
			SELECT ARRAY(SELECT i->>'id' FROM jsonb_array_elements(items) AS i)
			  FROM onemem.recall_traces
			 WHERE tenant_id = $1 AND user_id = $2 AND id = $3::uuid
			   FOR SHARE`, scope.TenantID, scope.UserID, traceID).Scan(&known)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrNotFound
		}
		if err != nil {
			return err
		}
		if len(itemIDs) == 0 {
			itemIDs = []string{""}
		} else if !containsAll(known, itemIDs) {
			return domain.ErrItemNotInRecall
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO onemem.recall_feedback (tenant_id, trace_id, user_id, item_id, verdict)
			SELECT DISTINCT $1::uuid, $2::uuid, $3::uuid, item, $5 FROM unnest($4::text[]) AS item
			ON CONFLICT (tenant_id, trace_id, item_id)
			DO UPDATE SET verdict = excluded.verdict, created_at = now()`,
			scope.TenantID, traceID, scope.UserID, itemIDs, verdict)
		return err
	})
}

func containsAll(have, want []string) bool {
	set := make(map[string]bool, len(have))
	for _, v := range have {
		set[v] = true
	}
	for _, v := range want {
		if !set[v] {
			return false
		}
	}
	return true
}
