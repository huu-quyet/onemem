package postgres

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/domain/fts"
)

// projectNote turns an explicit note into a fact: the note is the statement.
func projectNote(ctx context.Context, tx pgx.Tx, scope domain.Scope, ev *event.Event, now time.Time) error {
	if ev.Content == nil || strings.TrimSpace(*ev.Content) == "" {
		return nil
	}
	// The row in this transaction holds what the journal accepted: its scope key,
	// its retention class and its time.
	src, err := lockEvidence(ctx, tx, scope, []string{ev.EventID})
	if err != nil {
		return err
	}
	in := domain.FactInput{Statement: *ev.Content, Kind: "fact", Confidence: noteConfidence, AgentID: ev.AgentID}
	if ev.Note != nil {
		in.Tags = ev.Note.Tags
	}
	_, err = writeFact(ctx, tx, scope, in, src, []string{ev.EventID}, "", now)
	return err
}

// noteConfidence is what one explicit note is worth before anything confirms it.
const noteConfidence = 0.7

// RecallFacts runs the lexical recall over current facts.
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
			       `+factTags+`,
			       ts_rank(statement_tsv, to_tsquery('simple', $3)) AS rank
			FROM onemem.memory_facts
			WHERE tenant_id = $1 AND user_id = $2
			  AND tx_to IS NULL
			  AND (($7::timestamptz IS NULL AND valid_to IS NULL)
			    OR ($7::timestamptz IS NOT NULL AND valid_from <= $7 AND (valid_to IS NULL OR valid_to > $7)))
			  AND (scope <> 'project' OR scope_key = $8)
			  AND statement_tsv @@ to_tsquery('simple', $3)
			  AND confidence >= $4
			  AND (cardinality($5::text[]) = 0 OR kind = ANY($5::text[]))
			ORDER BY rank DESC, confidence DESC, valid_from DESC, statement, id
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
