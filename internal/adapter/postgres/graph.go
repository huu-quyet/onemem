package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/fts"
)

// RecallFactsGraph is the entity-graph source, a two-level spreading
// activation: entities whose name matches a query term activate the facts
// linked to them (score 1); those facts activate their other entities, whose
// facts score domain.GraphHopDecay. A fact keeps its best score. It is a bounded
// CTE, so the cost tracks the matched entities, not the whole graph.
func (s *Store) RecallFactsGraph(ctx context.Context, scope domain.Scope, q domain.Query) ([]domain.FactHit, error) {
	terms := fts.Terms(q.Text)
	if len(terms) == 0 {
		return nil, nil
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 8
	}
	if limit > 100 {
		limit = 100
	}
	var out []domain.FactHit
	// Row level security needs the tenant setting, which withTenant applies; a
	// bare pool query would read no row at all.
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
		WITH matched AS (
		  SELECT DISTINCT e.id
		    FROM onemem.entities e
		   WHERE e.tenant_id = $1 AND e.user_id = $2
		     AND EXISTS (
		       SELECT 1 FROM unnest($3::text[]) t
		        WHERE e.name ILIKE '%' || t || '%'
		     )
		), hop0 AS (
		  SELECT DISTINCT fe.fact_id
		    FROM onemem.fact_entities fe
		    JOIN matched m ON m.id = fe.entity_id
		   WHERE fe.tenant_id = $1
		), siblings AS (
		  SELECT DISTINCT fe.entity_id
		    FROM onemem.fact_entities fe
		    JOIN hop0 h ON h.fact_id = fe.fact_id
		   WHERE fe.tenant_id = $1
		     AND fe.entity_id NOT IN (SELECT id FROM matched)
		), scored AS (
		  SELECT fact_id, 1.0::real AS score FROM hop0
		  UNION ALL
		  SELECT fe.fact_id, $7::real
		    FROM onemem.fact_entities fe
		    JOIN siblings sb ON sb.entity_id = fe.entity_id
		   WHERE fe.tenant_id = $1
		), best AS (
		  SELECT fact_id, max(score) AS score FROM scored GROUP BY fact_id
		)
		SELECT f.id::text, f.kind, f.statement, f.confidence, f.valid_from, f.valid_to,
		       f.source_event_ids::text[], `+factTags+`
		  FROM onemem.memory_facts f
		  JOIN best ON best.fact_id = f.id
		 WHERE f.tenant_id = $1 AND f.user_id = $2
		   AND f.tx_to IS NULL
		   AND (($8::timestamptz IS NULL AND f.valid_to IS NULL)
		     OR ($8::timestamptz IS NOT NULL AND f.valid_from <= $8 AND (f.valid_to IS NULL OR f.valid_to > $8)))
		   AND f.confidence >= $4
		   AND (f.scope <> 'project' OR f.scope_key = $5)
		 ORDER BY best.score DESC, f.confidence DESC, f.valid_from DESC, f.statement, f.id
		 LIMIT $6`,
			scope.TenantID, scope.UserID, terms, q.MinConfidence, scope.ScopeKey, limit, domain.GraphHopDecay, q.ValidAt)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var h domain.FactHit
			if err := rows.Scan(&h.ID, &h.Kind, &h.Statement, &h.Confidence, &h.ValidFrom, &h.ValidTo,
				&h.SourceEventIDs, &h.Tags); err != nil {
				return err
			}
			out = append(out, h)
		}
		return rows.Err()
	})
	return out, err
}
