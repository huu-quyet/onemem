package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/domain/fts"
)

// projectNote turns an explicit note event into a fact. P0 has no LLM
// extraction: the note statement is the fact, deduped by exact statement.
func projectNote(ctx context.Context, tx pgx.Tx, scope domain.Scope, ev *event.Event) error {
	if ev.Content == nil {
		return nil
	}
	stmt := strings.TrimSpace(*ev.Content)
	if stmt == "" {
		return nil
	}

	// A note sent from inside a project is a project fact; the same sentence in
	// another project, or outside any project, is a separate row.
	rowScope, rowKey := domain.RowScope(domain.EventScopeKey(ev))
	var (
		id      string
		conf    float64
		sources []string
	)
	err := tx.QueryRow(ctx, `
		SELECT id::text, confidence, source_event_ids::text[]
		FROM onemem.memory_facts
		WHERE tenant_id = $1 AND user_id = $2 AND statement = $3
		  AND scope = $4 AND scope_key = $5
		  AND valid_to IS NULL AND tx_to IS NULL
		ORDER BY created_at DESC LIMIT 1`,
		scope.TenantID, ev.UserID, stmt, rowScope, rowKey).Scan(&id, &conf, &sources)
	if err == nil {
		sources = appendUnique(sources, ev.EventID, 128)
		_, err = tx.Exec(ctx, `
			UPDATE onemem.memory_facts
			SET confidence = LEAST(1.0, $3::real), source_event_ids = $4::text[]::uuid[], updated_at = now()
			WHERE tenant_id = $1 AND user_id = $5 AND id = $2`,
			scope.TenantID, id, conf+0.05, sources, ev.UserID)
		if err != nil {
			return err
		}
		return bumpEpoch(ctx, tx, scope, "epoch_hot", 1)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}

	var agent any
	if ev.AgentID != "" {
		agent = ev.AgentID
	}
	// Retention follows the statement, not just the journal row: a fact derived
	// from a short-retention or legal-hold note must be purged or kept with it.
	privacy := []byte("null")
	if ev.Privacy != nil {
		encoded, err := json.Marshal(ev.Privacy)
		if err != nil {
			return fmt.Errorf("marshal privacy: %w", err)
		}
		privacy = encoded
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO onemem.memory_facts
		  (id, tenant_id, user_id, agent_id, scope, scope_key, kind, statement, confidence, valid_from, source_event_ids, privacy)
		VALUES ($1, $2, $3, $4, $8, $9, 'fact', $5, 0.7, now(), $6::text[]::uuid[], $7::jsonb)`,
		event.NewUUIDv7(), scope.TenantID, ev.UserID, agent, stmt, []string{ev.EventID}, privacy,
		rowScope, rowKey)
	if err != nil {
		return err
	}
	return bumpEpoch(ctx, tx, scope, "epoch_hot", 1)
}

func appendUnique(in []string, id string, max int) []string {
	for _, s := range in {
		if s == id {
			return in
		}
	}
	if len(in) >= max {
		return in
	}
	return append(in, id)
}

// RecallFacts runs the P0 lexical recall over current facts.
func (s *Store) RecallFacts(ctx context.Context, scope domain.Scope, q domain.Query) ([]domain.FactHit, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = 8
	}
	if limit > 100 {
		limit = 100
	}
	kinds := q.Kinds
	if kinds == nil {
		kinds = []string{}
	}
	terms := fts.Terms(q.Text)
	if len(terms) == 0 {
		return nil, nil
	}
	tsQuery := fts.PGQuery(terms, q.Any)

	// $7 NULL = current facts only; otherwise facts valid at that instant.
	// A tombstoned fact (tx_to set) is hidden in both modes.
	var out []domain.FactHit
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id::text, kind, statement, confidence, valid_from, valid_to, source_event_ids::text[],
			       coalesce((SELECT array_agg(t) FROM jsonb_array_elements_text(extra->'tags') AS t), '{}'),
			       ts_rank(statement_tsv, to_tsquery('simple', $3))
			FROM onemem.memory_facts
			WHERE tenant_id = $1 AND user_id = $2
			  AND tx_to IS NULL
			  AND (($7::timestamptz IS NULL AND valid_to IS NULL)
			    OR ($7::timestamptz IS NOT NULL AND valid_from <= $7 AND (valid_to IS NULL OR valid_to > $7)))
			  AND (scope <> 'project' OR scope_key = $8)
			  AND statement_tsv @@ to_tsquery('simple', $3)
			  AND confidence >= $4
			  AND (cardinality($5::text[]) = 0 OR kind = ANY($5::text[]))
			ORDER BY 8 DESC, confidence DESC
			LIMIT $6`,
			scope.TenantID, scope.UserID, tsQuery, q.MinConfidence, kinds, limit, q.ValidAt, scope.ScopeKey)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var (
				h   domain.FactHit
				raw float32
			)
			if err := rows.Scan(&h.ID, &h.Kind, &h.Statement, &h.Confidence, &h.ValidFrom, &h.ValidTo,
				&h.SourceEventIDs, &h.Tags, &raw); err != nil {
				return err
			}
			h.Score = float64(raw)
			out = append(out, h)
		}
		return rows.Err()
	})
	return out, err
}

// CloseFacts closes facts by id and bumps the hot epoch in the same tx.
func (s *Store) CloseFacts(ctx context.Context, scope domain.Scope, ids []string) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	var n int
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE onemem.memory_facts
			SET valid_to = now(), tx_to = now(), updated_at = now()
			WHERE tenant_id = $1 AND id = ANY($2::text[]::uuid[])
			  AND valid_to IS NULL AND tx_to IS NULL`, scope.TenantID, ids)
		if err != nil {
			return err
		}
		n = int(tag.RowsAffected())
		if n > 0 {
			return bumpEpoch(ctx, tx, scope, "epoch_hot", 1)
		}
		return nil
	})
	return n, err
}

// RedactEvents overwrites content while keeping the journal row.
func (s *Store) RedactEvents(ctx context.Context, scope domain.Scope, ids []string) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	var n int
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE onemem.events
			SET content = '[REDACTED]', content_ref = NULL, content_bytes = 0,
			    content_sha256 = NULL,
			    privacy = coalesce(privacy, '{}'::jsonb) || jsonb_build_object('redacted', true)
			WHERE tenant_id = $1 AND id = ANY($2::text[]::uuid[])`, scope.TenantID, ids)
		if err != nil {
			return err
		}
		n = int(tag.RowsAffected())
		return nil
	})
	return n, err
}
