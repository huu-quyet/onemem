package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
)

// erasure names the memory to erase. Forget and the retention purge both build
// one, so a derived row cannot be reached by one of them only.
type erasure struct {
	tenantID string
	// userID limits the erasure to one user; the purge covers the tenant.
	userID    string
	sessionID string
	events    []string
	facts     []string
	// keepHeld spares what also rests on a legal_hold source.
	keepHeld bool
}

type erased struct {
	events                     []string // redacted now, compaction summaries included
	summaries                  int
	factIDs                    []string
	factsClosed                int
	candidates, episodes       int
	lessons, decisions, habits int
	profiles                   int
	registry                   int // skill and procedure versions
}

func (e erased) derived() int {
	return len(e.factIDs) + e.summaries + e.episodes + e.lessons + e.decisions + e.habits + e.profiles + e.registry
}

// erase redacts the journal rows first and then everything written from them.
// The order matters: a writer that holds the events is waited for, and its rows
// are visible to the statements that follow.
func erase(ctx context.Context, tx pgx.Tx, e erasure) (erased, error) {
	var out erased
	if err := lockSessionsOf(ctx, tx, e.tenantID, e.events); err != nil {
		return out, err
	}
	var err error
	if out.events, err = redactEvents(ctx, tx, e.tenantID, e.events); err != nil {
		return out, err
	}
	summaries, err := summariesOf(ctx, tx, e, out.events)
	if err != nil {
		return out, err
	}
	if summaries, err = redactEvents(ctx, tx, e.tenantID, summaries); err != nil {
		return out, err
	}
	out.summaries = len(summaries)
	out.events = append(out.events, summaries...)
	events := append(append([]string{}, e.events...), summaries...)

	if _, err := tx.Exec(ctx, `
		SELECT 1 FROM onemem.users
		 WHERE tenant_id = $1 AND (nullif($2, '') IS NULL OR id = nullif($2, '')::uuid)
		 ORDER BY id FOR NO KEY UPDATE`, e.tenantID, e.userID); err != nil {
		return out, fmt.Errorf("lock users: %w", err)
	}
	if err := eraseFacts(ctx, tx, e, events, &out); err != nil {
		return out, err
	}
	for _, d := range []struct {
		table, pred string
		args        []any
		count       *int
	}{
		{"memory_candidates", `source_event_ids && $3::text[]::uuid[]`,
			[]any{events}, &out.candidates},
		// An episode quotes the goal and the actions of its turns.
		{"episodes", `(event_ids && $3::text[]::uuid[] OR session_id = nullif($4, '')::uuid)`,
			[]any{events, e.sessionID}, &out.episodes},
		{"lessons", `event_id = ANY($3::text[]::uuid[])`, []any{events}, &out.lessons},
		{"decisions", `event_id = ANY($3::text[]::uuid[])`, []any{events}, &out.decisions},
		{"habit_observations", `event_id = ANY($3::text[]::uuid[])`, []any{events}, &out.habits},
		// Every version that cites the event goes. An older one that does not is
		// not activated in its place: nobody chose to go back to it.
		{"profiles", `source_event_ids && $3::text[]::uuid[]`, []any{events}, &out.profiles},
		// A trace has no text, but its ids still say what was asked about.
		{"recall_traces", `(source_event_ids && $3::text[]::uuid[] OR session_id = nullif($4, '')
			OR EXISTS (SELECT 1 FROM jsonb_array_elements(items) AS i WHERE i->>'id' = ANY($5::text[])))`,
			[]any{events, e.sessionID, append(append([]string{}, e.facts...), out.factIDs...)}, nil},
	} {
		n, err := deleteDerived(ctx, tx, e, d.table, d.pred, d.args...)
		if err != nil {
			return out, err
		}
		if d.count != nil {
			*d.count = n
		}
	}
	out.registry, err = eraseRegistry(ctx, tx, e, events)
	return out, err
}

// eraseRegistry deletes the skill and procedure versions a user wrote for
// themselves from the events. Versions owned by a group, an agent or the tenant
// stay: other people work with them, and memory.forget is not the right to take
// them away. A run stays as a count without the report of the host.
func eraseRegistry(ctx context.Context, tx pgx.Tx, e erasure, events []string) (int, error) {
	const cites = `user_id IS NOT NULL AND source_event_ids && $3::text[]::uuid[]`
	if _, err := tx.Exec(ctx, `
		UPDATE onemem.skills SET supersedes_id = NULL
		 WHERE tenant_id = $1 AND (nullif($2, '') IS NULL OR user_id = nullif($2, '')::uuid)
		   AND supersedes_id IN (SELECT id FROM onemem.skills WHERE tenant_id = $1 AND `+cites+`)`,
		e.tenantID, e.userID, events); err != nil {
		return 0, fmt.Errorf("unlink skills: %w", err)
	}
	total := 0
	for _, table := range []string{"skills", "procedures"} {
		n, err := deleteDerived(ctx, tx, e, table, cites, events)
		if err != nil {
			return 0, err
		}
		total += n
	}
	if _, err := tx.Exec(ctx, `
		UPDATE onemem.procedure_runs SET outcome = NULL, event_ids = '{}'
		 WHERE tenant_id = $1 AND (nullif($2, '') IS NULL OR user_id = nullif($2, '')::uuid)
		   AND (event_ids && $3::text[]::uuid[] OR session_id = nullif($4, '')::uuid)`,
		e.tenantID, e.userID, events, e.sessionID); err != nil {
		return 0, fmt.Errorf("erase run outcomes: %w", err)
	}
	return total, nil
}

// settleErasure makes cached and stored copies of the erased text unreachable.
func settleErasure(ctx context.Context, tx pgx.Tx, e erasure) error {
	if _, err := tx.Exec(ctx, `
		UPDATE onemem.users
		   SET epoch_hot = epoch_hot + 1, epoch_cold = epoch_cold + 1, updated_at = now()
		 WHERE tenant_id = $1 AND (nullif($2, '') IS NULL OR id = nullif($2, '')::uuid)`, e.tenantID, e.userID); err != nil {
		return fmt.Errorf("bump epochs: %w", err)
	}
	// A stored compact response repeats the summary.
	_, err := deleteDerived(ctx, tx, e, "idempotency_keys", "true")
	return err
}

func deleteDerived(ctx context.Context, tx pgx.Tx, e erasure, table, pred string, args ...any) (int, error) {
	tag, err := tx.Exec(ctx, `DELETE FROM onemem.`+table+`
		 WHERE tenant_id = $1 AND (nullif($2, '') IS NULL OR user_id = nullif($2, '')::uuid) AND `+pred,
		append([]any{e.tenantID, e.userID}, args...)...)
	if err != nil {
		return 0, fmt.Errorf("erase %s: %w", table, err)
	}
	return int(tag.RowsAffected()), nil
}

// eraseFacts closes the facts and clears their content. The row stays, so
// provenance counters remain honest. A fact that was replaced earlier is erased
// too: valid_at can still reach it.
func eraseFacts(ctx context.Context, tx pgx.Tx, e erasure, events []string, out *erased) error {
	rows, err := tx.Query(ctx, `
		WITH hit AS (
		  SELECT id, valid_to IS NULL AND tx_to IS NULL AS live
		    FROM onemem.memory_facts
		   WHERE tenant_id = $1 AND (nullif($2, '') IS NULL OR user_id = nullif($2, '')::uuid)
		     AND (source_event_ids && $3::text[]::uuid[] OR id = ANY($4::text[]::uuid[]))
		     AND NOT ($5 AND coalesce(privacy->>'retention_class', '') = 'legal_hold')
		     AND statement <> '[REDACTED]'
		   ORDER BY id
		     FOR UPDATE
		)
		UPDATE onemem.memory_facts f
		   SET valid_to = coalesce(f.valid_to, greatest(now(), f.valid_from + interval '1 microsecond')),
		       tx_to = coalesce(f.tx_to, greatest(now(), f.tx_from + interval '1 microsecond')),
		       statement = '[REDACTED]', subject = NULL, predicate = NULL, object = NULL,
		       embedding = NULL, embedding_model = NULL, extra = '{}'::jsonb,
		       privacy = coalesce(f.privacy, '{}'::jsonb) ||
		                 jsonb_build_object('redacted', true, 'redacted_at', now()),
		       updated_at = now()
		  FROM hit WHERE f.id = hit.id
		RETURNING f.id::text, hit.live`,
		e.tenantID, e.userID, events, validUUIDs(e.facts), e.keepHeld)
	if err != nil {
		return fmt.Errorf("erase facts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			id   string
			live bool
		)
		if err := rows.Scan(&id, &live); err != nil {
			return err
		}
		out.factIDs = append(out.factIDs, id)
		if live {
			out.factsClosed++
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("erase facts: %w", err)
	}
	if len(out.factIDs) == 0 {
		return nil
	}
	if err := pruneRedactedEntities(ctx, tx, e.tenantID); err != nil {
		return fmt.Errorf("prune entities: %w", err)
	}
	return nil
}

// lockSessionsOf orders the erasure against compactions and appends of the same
// sessions, so no summary of the erased turns is written behind it.
func lockSessionsOf(ctx context.Context, tx pgx.Tx, tenantID string, events []string) error {
	if len(events) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `
		SELECT 1 FROM onemem.sessions
		 WHERE tenant_id = $1 AND id IN (
		   SELECT session_id FROM onemem.events WHERE tenant_id = $1 AND id = ANY($2::text[]::uuid[]))
		 ORDER BY id FOR NO KEY UPDATE`, tenantID, events)
	if err != nil {
		return fmt.Errorf("lock sessions: %w", err)
	}
	return nil
}

// summariesOf finds the compaction summaries that were written over the events.
// A summary cites no ids, so it is found by the range it covers.
func summariesOf(ctx context.Context, tx pgx.Tx, e erasure, events []string) ([]string, error) {
	if len(events) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `
		SELECT c.id::text
		  FROM (SELECT session_id, min(seq) AS first FROM onemem.events
		         WHERE tenant_id = $1 AND id = ANY($2::text[]::uuid[]) GROUP BY session_id) s
		  JOIN onemem.events c ON c.tenant_id = $1 AND c.session_id = s.session_id AND c.kind = 'compaction'
		 WHERE coalesce((c.compaction->>'covered_to_seq')::bigint, c.seq) >= s.first
		   AND coalesce(nullif(c.content, ''), c.compaction->>'summary', '') NOT IN ('', '[REDACTED]')
		   AND NOT ($3 AND coalesce(c.privacy->>'retention_class', '') = 'legal_hold')`,
		e.tenantID, events, e.keepHeld)
	if err != nil {
		return nil, fmt.Errorf("find summaries: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// redactEvents clears the content of the events that still have some and
// returns their ids. The application role may update only the content columns,
// so the scrub runs through a definer function that repeats the owner check.
func redactEvents(ctx context.Context, tx pgx.Tx, tenantID string, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `
		SELECT id::text, user_id::text FROM onemem.events
		 WHERE tenant_id = $1 AND id = ANY($2::text[]::uuid[])
		   AND (content IS DISTINCT FROM '[REDACTED]' OR tool IS NOT NULL OR note IS NOT NULL
		        OR decision IS NOT NULL OR extra IS DISTINCT FROM '{}'::jsonb)
		 ORDER BY id FOR UPDATE`, tenantID, ids)
	if err != nil {
		return nil, fmt.Errorf("select events to redact: %w", err)
	}
	byUser := map[string][]string{}
	var id, user string
	if _, err := pgx.ForEachRow(rows, []any{&id, &user}, func() error {
		byUser[user] = append(byUser[user], id)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("select events to redact: %w", err)
	}
	var out []string
	for user, ids := range byUser {
		rows, err := tx.Query(ctx,
			`SELECT r::text FROM onemem.redact_events($1::uuid, $2::uuid, $3::uuid[]) AS r`, tenantID, user, ids)
		if err != nil {
			return nil, fmt.Errorf("redact events: %w", err)
		}
		done, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, fmt.Errorf("redact events: %w", err)
		}
		out = append(out, done...)
	}
	return out, nil
}

// erasureOf starts an erasure limited to the user in scope.
func erasureOf(scope domain.Scope) erasure {
	return erasure{tenantID: scope.TenantID, userID: scope.UserID}
}
