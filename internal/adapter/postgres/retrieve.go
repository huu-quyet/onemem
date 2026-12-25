package postgres

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/fts"
)

// exactVectorScanLimit is the number of live facts at which the vector source
// stops scanning exactly and switches to the HNSW index. Below it a pre-filtered
// exact scan is both faster and higher recall than an approximate one.
const exactVectorScanLimit = 2000

// recallKinds normalizes the kind filter: nil means "every kind".
func recallKinds(kinds []string) []string {
	if kinds == nil {
		return []string{}
	}
	return kinds
}

// liveVectors counts a tenant's embedded facts, capped so the probe stays
// cheap on a large tenant.
func liveVectors(ctx context.Context, tx pgx.Tx, scope domain.Scope, kindFilter []string, scopeKey string) (int, error) {
	var n int
	err := tx.QueryRow(ctx, `
		SELECT count(*) FROM (
			SELECT 1 FROM onemem.memory_facts
			 WHERE tenant_id = $1 AND user_id = $2
			   AND tx_to IS NULL AND valid_to IS NULL AND embedding IS NOT NULL
			   AND (cardinality($3::text[]) = 0 OR kind = ANY($3::text[]))
			   AND (scope <> 'project' OR scope_key = $5)
			 LIMIT $4
		) live`, scope.TenantID, scope.UserID, kindFilter, exactVectorScanLimit+1, scopeKey).Scan(&n)
	return n, err
}

const vectorSelect = `
	SELECT id::text, kind, statement, confidence, valid_from, valid_to,
	       source_event_ids::text[],
	       ` + factTags + `,
	       1 - (embedding <=> $3::vector) AS score
	FROM onemem.memory_facts
	WHERE tenant_id = $1 AND user_id = $2
	  AND tx_to IS NULL
	  AND (($7::timestamptz IS NULL AND valid_to IS NULL)
	    OR ($7::timestamptz IS NOT NULL AND valid_from <= $7 AND (valid_to IS NULL OR valid_to > $7)))
	  AND (scope <> 'project' OR scope_key = $8)
	  AND confidence >= $4
	  AND (cardinality($5::text[]) = 0 OR kind = ANY($5::text[]))
	  AND embedding IS NOT NULL
	  AND ($9::uuid[] IS NULL OR id = ANY($9::uuid[]))`

// RecallFactsVector ranks live facts by cosine similarity. Small tenants get an
// exact pre-filtered sort; large ones use the global HNSW index with iterative
// scan so the tenant filter is applied while the index is walked. A complete
// external copy, when there is one, proposes the facts instead.
func (s *Store) RecallFactsVector(ctx context.Context, scope domain.Scope, q domain.Query, vec []float32) ([]domain.FactHit, error) {
	if len(vec) == 0 {
		return nil, nil
	}
	if q.Limit <= 0 {
		q.Limit = 8
	}
	q.Limit = min(q.Limit, 100)
	if x := s.external.Load(); x != nil {
		return s.externalFacts(ctx, x, scope, q, vec)
	}
	return s.factsByVector(ctx, scope, q, vec, nil)
}

// factsByVector scores the live facts, or only the ones named in among.
func (s *Store) factsByVector(ctx context.Context, scope domain.Scope, q domain.Query, vec []float32, among []string) ([]domain.FactHit, error) {
	kinds := recallKinds(q.Kinds)
	lit := vectorLiteral(vec)

	var out []domain.FactHit
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		n := len(among)
		if among == nil {
			var err error
			if n, err = liveVectors(ctx, tx, scope, kinds, scope.ScopeKey); err != nil {
				return err
			}
		}
		query := `
			WITH filtered AS MATERIALIZED (` + vectorSelect + `
			)
			SELECT * FROM filtered ORDER BY score DESC, valid_from DESC, statement, id LIMIT $6`
		if n > exactVectorScanLimit {
			// Iterative scan widens the HNSW walk until the filter is
			// satisfied, which keeps a small tenant from being crowded out by
			// a large one. Both GUCs are optional: a pgvector older than 0.8
			// only has ef_search, and a connection that never loaded the
			// extension rejects both.
			trySetLocal(ctx, tx, `SET LOCAL hnsw.ef_search = 200`)
			trySetLocal(ctx, tx, `SET LOCAL hnsw.iterative_scan = 'relaxed_order'`)
			trySetLocal(ctx, tx, `SET LOCAL hnsw.max_scan_tuples = 40000`)
			query = vectorSelect + `
			ORDER BY embedding <=> $3::vector
			LIMIT $6`
		}
		rows, err := tx.Query(ctx, query,
			scope.TenantID, scope.UserID, lit, q.MinConfidence, kinds, q.Limit, q.ValidAt, scope.ScopeKey, among)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var (
				h   domain.FactHit
				raw float64
			)
			if err := rows.Scan(&h.ID, &h.Kind, &h.Statement, &h.Confidence, &h.ValidFrom, &h.ValidTo,
				&h.SourceEventIDs, &h.Tags, &raw); err != nil {
				return err
			}
			h.Score = raw
			out = append(out, h)
		}
		return rows.Err()
	})
	return out, err
}

// trySetLocal applies a session-local GUC without aborting the transaction when
// the server does not know it. A failed SET poisons the transaction, so the
// statement runs under a savepoint that is rolled back on error.
func trySetLocal(ctx context.Context, tx pgx.Tx, stmt string) {
	if _, err := tx.Exec(ctx, "SAVEPOINT onemem_guc"); err != nil {
		return
	}
	if _, err := tx.Exec(ctx, stmt); err != nil {
		_, _ = tx.Exec(ctx, "ROLLBACK TO SAVEPOINT onemem_guc")
	}
	_, _ = tx.Exec(ctx, "RELEASE SAVEPOINT onemem_guc")
}

// rankedEvents builds the query for n terms, bound from $6 on. It ranks like BM25,
// which ts_rank is not: a term that few of the matching events contain weighs
// more, and a long event does not win by length. ts_rank of one term is its
// frequency, already damped. The length counts for 0.3 (b in BM25): chosen on
// LoCoMo, checked on LongMemEval. The statistics come from the matching rows, so
// no table of document frequencies has to be kept.
//
// An OR of twelve terms can match a user's whole history, so the work per row
// stays small: each query is parsed once (the sub-selects), and the weights are
// computed once. MATERIALIZED is needed: with stale table statistics PostgreSQL
// otherwise recomputes the weights for every row, which took 20 s on 12,000 events.
//
// Decisions are left out: the journal keeps the rejected and superseded ones, and
// only the register knows which are in force.
func rankedEvents(n int) string {
	freqs, weights, sum := make([]string, n), make([]string, n), make([]string, n)
	for i := range n {
		freqs[i] = fmt.Sprintf("ts_rank(content_tsv, (SELECT to_tsquery('simple', $%d)))::float8 AS f%d", i+6, i)
		found := fmt.Sprintf("count(*) FILTER (WHERE f%d > 0)", i)
		weights[i] = fmt.Sprintf("ln(1 + (count(*) - %s + 0.5) / (%s + 0.5))::float8 AS w%d", found, found, i)
		sum[i] = fmt.Sprintf("f%d * w%d", i, i)
	}
	return `
	WITH hit AS MATERIALIZED (
		SELECT id, session_id, kind, ts, content, length(content_tsv)::float8 AS len,
		       ` + strings.Join(freqs, ", ") + `
		  FROM onemem.events
		 WHERE tenant_id = $1 AND user_id = $2
		   AND content_tsv @@ (SELECT to_tsquery('simple', $3))
		   AND kind IN ('turn', 'note')
		   AND scope_key IN ('', $5)
	), stat AS MATERIALIZED (
		SELECT greatest(avg(len), 1) AS avg_len, ` + strings.Join(weights, ", ") + ` FROM hit
	)
	SELECT id::text, session_id::text, kind, ts, coalesce(content, ''),
	       (` + strings.Join(sum, " + ") + `) / (0.7::float8 + 0.3::float8 * len / avg_len) AS rank
	  FROM hit, stat
	 ORDER BY rank DESC, ts DESC, content, id
	 LIMIT $4`
}

// RecallEvents runs the journal full-text source.
func (s *Store) RecallEvents(ctx context.Context, scope domain.Scope, q domain.Query) ([]domain.EventHit, error) {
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
	args := []any{scope.TenantID, scope.UserID, fts.PGQuery(terms, q.Any), limit, scope.ScopeKey}
	for _, term := range terms {
		args = append(args, term)
	}

	var out []domain.EventHit
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, rankedEvents(len(terms)), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var h domain.EventHit
			if err := rows.Scan(&h.ID, &h.SessionID, &h.Kind, &h.Ts, &h.Content, &h.Score); err != nil {
				return err
			}
			out = append(out, h)
		}
		return rows.Err()
	})
	return out, err
}

// RecentQueries returns one user turn per earlier session, newest first.
func (s *Store) RecentQueries(ctx context.Context, scope domain.Scope, excludeSessionID string, limit int) ([]domain.QuerySample, error) {
	if limit <= 0 {
		return nil, nil
	}
	var out []domain.QuerySample
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			WITH recent AS (
				SELECT DISTINCT ON (session_id) session_id::text AS sid, content, ts
				  FROM onemem.events
				 WHERE tenant_id = $1 AND user_id = $2
				   AND kind = 'turn' AND role = 'user'
				   AND session_id::text <> $3
				   AND content IS NOT NULL AND content <> '[REDACTED]'
				 ORDER BY session_id, ts DESC
			)
			SELECT sid, content FROM recent ORDER BY ts DESC LIMIT $4`,
			scope.TenantID, scope.UserID, excludeSessionID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var q domain.QuerySample
			if err := rows.Scan(&q.SessionID, &q.Text); err != nil {
				return err
			}
			out = append(out, q)
		}
		return rows.Err()
	})
	return out, err
}
