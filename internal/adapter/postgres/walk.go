package postgres

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/huu-quyet/onemem/internal/domain"
)

const (
	// maxNameMatches bounds the names compared word by word with the question.
	maxNameMatches = 500
	// walkTimeout keeps a question that matches very much from holding a connection
	// that other users need. It is for all statements of a walk together.
	walkTimeout = 3 * time.Second
)

// walkVisible are the facts f that the caller may see at the time asked.
const walkVisible = `f.tenant_id = $1 AND f.user_id = $2 AND f.tx_to IS NULL
     AND (($5::timestamptz IS NULL AND f.valid_to IS NULL)
       OR ($5::timestamptz IS NOT NULL AND f.valid_from <= $5 AND (f.valid_to IS NULL OR f.valid_to > $5)))
     AND f.confidence >= $6
     AND (f.scope <> 'project' OR f.scope_key = $7)`

// startNames finds the entities a question names. A name counts when the question has
// all of its words; only without such a name is a shared word enough, because a word
// like "project" is part of many names. A name without a visible fact is left out: it
// leads nowhere and would hide the names that do.
//
// SQL compares letters, and only the first names are then compared by words. So names that
// the question contains as they are come first, then those that share the most letters.
func startNames(ctx context.Context, tx pgx.Tx, scope domain.Scope, q domain.WalkQuery) ([]string, error) {
	asked := map[string]bool{}
	like := []string{}
	for _, word := range domain.NameWords(q.About) {
		if asked[word] {
			continue
		}
		asked[word] = true
		if utf8.RuneCountInString(word) > 1 { // a single letter is in most names
			like = append(like, "%"+word+"%")
		}
	}
	if len(asked) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `
SELECT e.id::text, e.name
  FROM (SELECT id, name, strpos(lower($4::text), lower(name)) > 0 AS whole
          FROM onemem.entities WHERE tenant_id = $1 AND user_id = $2) e
 WHERE (e.whole OR e.name ILIKE ANY($3::text[]))
   AND EXISTS (SELECT 1 FROM onemem.fact_entities fe JOIN onemem.memory_facts f ON f.id = fe.fact_id
                WHERE fe.tenant_id = $1 AND fe.entity_id = e.id AND `+walkVisible+`)
 ORDER BY e.whole DESC,
       (SELECT coalesce(sum(length(p)), 0) FROM unnest($3::text[]) AS p WHERE e.name ILIKE p) DESC,
       length(e.name), e.name, e.id
 LIMIT $8`, scope.TenantID, scope.UserID, like, q.About, q.ValidAt, q.MinConfidence, scope.ScopeKey, maxNameMatches)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type match struct {
		id   string
		hits int
	}
	var whole, part []match
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		words := domain.NameWords(name)
		hits := 0
		for _, word := range words {
			if asked[word] {
				hits++
			}
		}
		switch {
		case hits == 0: // the letters of the question inside another word
		case hits == len(words):
			whole = append(whole, match{id, hits})
		default:
			part = append(part, match{id, hits})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(whole) == 0 {
		whole = part
	}
	slices.SortStableFunc(whole, func(a, b match) int { return b.hits - a.hits })
	ids := make([]string, 0, domain.WalkStartNames)
	for _, m := range whole[:min(len(whole), domain.WalkStartNames)] {
		ids = append(ids, m.id)
	}
	return ids, nil
}

// walkStep reads the facts linked to the names of the frontier, and the other names
// they lead to. What the caller may not see is left out here, not from the result: a
// fact that is hidden must not be a bridge between two that are not.
const walkStep = `
WITH linked AS (
  SELECT DISTINCT ON (f.id) f.id, e.name AS via, e.id AS via_id
    FROM unnest($3::text[]::uuid[]) WITH ORDINALITY AS front(entity_id, place)
    JOIN onemem.fact_entities fe ON fe.tenant_id = $1 AND fe.entity_id = front.entity_id
    JOIN onemem.entities e ON e.id = fe.entity_id
    JOIN onemem.memory_facts f ON f.id = fe.fact_id
   WHERE NOT (f.id = ANY($4::text[]::uuid[])) AND ` + walkVisible + `
   ORDER BY f.id, front.place
)
SELECT f.id::text, f.kind, f.statement, f.confidence, f.valid_from, f.valid_to, f.source_event_ids::text[],
       ` + factTags + `,
       coalesce(f.subject, ''), coalesce(f.predicate, ''), coalesce(f.object, ''), linked.via, linked.via_id::text,
       coalesce((SELECT old.statement FROM onemem.memory_facts old
                  WHERE old.id = f.supersedes_id AND old.tenant_id = $1 AND old.user_id = $2
                    AND old.statement <> '[REDACTED]' AND (old.scope <> 'project' OR old.scope_key = $7)), ''),
       ARRAY(SELECT fe.entity_id::text FROM onemem.fact_entities fe
              WHERE fe.tenant_id = $1 AND fe.fact_id = f.id ORDER BY fe.role, fe.entity_id)
  FROM linked JOIN onemem.memory_facts f ON f.id = linked.id
 ORDER BY f.confidence DESC, f.valid_from DESC, f.id
 LIMIT $8`

// walked is a fact with the names it has and the one that led to it.
type walked struct {
	domain.LinkedFact
	viaID string
	names []string
}

// WalkFacts follows the names that facts share, starting from the names in q.About,
// and returns the nearest facts first.
func (s *Store) WalkFacts(ctx context.Context, scope domain.Scope, q domain.WalkQuery) ([]domain.LinkedFact, error) {
	depth := min(max(q.Depth, 1), domain.MaxWalkDepth)
	limit := min(max(q.Limit, 1), 100)
	if about := []rune(q.About); len(about) > domain.MaxWalkAbout {
		q.About = string(about[:domain.MaxWalkAbout])
	}
	var steps [][]walked
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		// PostgreSQL limits single statements, so each one gets the time that is left.
		// The database ends it then, and the connection stays usable.
		deadline := time.Now().Add(walkTimeout)
		limitNext := func() error {
			left := time.Until(deadline).Milliseconds()
			if left < 1 { // zero would switch the limit off
				return domain.ErrTooSlow
			}
			_, err := tx.Exec(ctx, "SELECT set_config('statement_timeout', $1, true)", strconv.FormatInt(left, 10))
			return err
		}
		if err := limitNext(); err != nil {
			return err
		}
		frontier, err := startNames(ctx, tx, scope, q)
		if err != nil {
			return err
		}
		known := map[string]bool{}
		for _, id := range frontier {
			known[id] = true
		}
		found := []string{}
		for step := 1; step <= depth && len(frontier) > 0; step++ {
			if err := limitNext(); err != nil {
				return err
			}
			rows, err := tx.Query(ctx, walkStep, scope.TenantID, scope.UserID, frontier, found, q.ValidAt,
				q.MinConfidence, scope.ScopeKey, domain.WalkFactsPerStep)
			if err != nil {
				return err
			}
			frontier = nil
			var facts []walked
			for rows.Next() {
				f := walked{LinkedFact: domain.LinkedFact{Step: step}}
				if err := rows.Scan(&f.ID, &f.Kind, &f.Statement, &f.Confidence, &f.ValidFrom, &f.ValidTo,
					&f.SourceEventIDs, &f.Tags, &f.Subject, &f.Predicate, &f.Object, &f.Via, &f.viaID, &f.Replaces, &f.names); err != nil {
					rows.Close()
					return err
				}
				facts = append(facts, f)
				found = append(found, f.ID)
				for _, id := range f.names {
					if !known[id] {
						known[id] = true
						frontier = append(frontier, id)
					}
				}
			}
			if err := rows.Err(); err != nil {
				return err
			}
			steps = append(steps, facts)
		}
		return nil
	})
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "57014" { // query_canceled
		return nil, domain.ErrTooSlow
	}
	return chooseWalked(steps, limit), err
}

// chooseWalked fits the walk into limit. A name with many facts of its own must not push
// out what they lead to, so each step may use half of the room that is left, and more
// only when the others leave it. A fact that leads to a chosen one is kept before others.
func chooseWalked(steps [][]walked, limit int) []domain.LinkedFact {
	room := make([]int, len(steps))
	left := limit
	for i, facts := range steps {
		share := left
		if i < len(steps)-1 {
			share = (left + 1) / 2
		}
		room[i] = min(share, len(facts))
		left -= room[i]
	}
	for i, facts := range steps {
		more := min(left, len(facts)-room[i])
		room[i] += more
		left -= more
	}
	chosen := make([][]domain.LinkedFact, len(steps))
	needed := map[string]bool{}
	for i := len(steps) - 1; i >= 0; i-- {
		var bridges, others []walked
		for _, f := range steps[i] {
			bridge := false
			for _, id := range f.names {
				if needed[id] {
					bridge = true
					delete(needed, id)
				}
			}
			if bridge {
				bridges = append(bridges, f)
			} else {
				others = append(others, f)
			}
		}
		needed = map[string]bool{}
		for _, f := range append(bridges, others...)[:room[i]] {
			chosen[i] = append(chosen[i], f.LinkedFact)
			needed[f.viaID] = true
		}
	}
	return slices.Concat(chosen...)
}
