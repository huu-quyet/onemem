package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/fts"
)

var errDryRun = errors.New("dry run")

// forgetQueryLimit bounds how many rows one semantic forget may resolve. A
// broader selector should be narrowed instead of deleting an unbounded set in
// one transaction.
const forgetQueryLimit = 10000

// Forget erases what the selector names and everything derived from it, in one
// transaction. dryRun counts but rolls back.
func (s *Store) Forget(ctx context.Context, scope domain.Scope, sel domain.ForgetSelector, dryRun bool) (domain.ForgetResult, error) {
	if err := checkSelector(sel); err != nil {
		return domain.ForgetResult{}, err
	}
	res := domain.ForgetResult{ReceiptID: uuid.Must(uuid.NewV7()).String()}
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		target, err := resolveForget(ctx, tx, scope, sel)
		if err != nil {
			return err
		}
		done, err := erase(ctx, tx, target)
		if err != nil {
			return err
		}
		if sel.Before != nil {
			if err := eraseRowsBefore(ctx, tx, target, *sel.Before, &done); err != nil {
				return err
			}
		}
		res.Tombstones = len(done.events) - done.summaries
		res.FactsClosed = done.factsClosed
		res.Candidates = done.candidates
		res.Derived = done.derived()
		if dryRun {
			return errDryRun
		}
		if err := settleErasure(ctx, tx, target); err != nil {
			return err
		}
		if target.sessionID != "" {
			sel.SessionID = target.sessionID
		}
		return recordForget(ctx, tx, scope, sel, res)
	})
	if errors.Is(err, errDryRun) {
		return res, nil
	}
	return res, err
}

func checkSelector(sel domain.ForgetSelector) error {
	set := 0
	for _, given := range []bool{sel.SessionID != "", len(sel.EventIDs) > 0, len(sel.FactIDs) > 0, sel.Query != "", sel.Before != nil} {
		if given {
			set++
		}
	}
	if set != 1 {
		return domain.ErrBadSelector
	}
	return nil
}

// resolveForget turns a selector into the ids to erase. Events that an earlier
// request already redacted are kept in the list, so repeating a forget still
// reaches rows derived from them.
func resolveForget(ctx context.Context, tx pgx.Tx, scope domain.Scope, sel domain.ForgetSelector) (erasure, error) {
	out := erasureOf(scope)
	var err error
	switch {
	case sel.SessionID != "":
		if out.sessionID, err = resolveSession(ctx, tx, scope, sel.SessionID); err != nil {
			return out, err
		}
		// Locked before its events are listed, so a turn that is being appended
		// is either listed or comes after the forget.
		if err := lockSession(ctx, tx, scope, out.sessionID); err != nil {
			return out, err
		}
		out.events, err = selectIDs(ctx, tx, scope, `SELECT id::text FROM onemem.events
			WHERE tenant_id = $1 AND user_id = $2 AND session_id = $3`, out.sessionID)
	case len(sel.EventIDs) > 0:
		out.events, err = selectIDs(ctx, tx, scope, `SELECT id::text FROM onemem.events
			WHERE tenant_id = $1 AND user_id = $2 AND id = ANY($3::text[]::uuid[])`, validUUIDs(sel.EventIDs))
	case sel.Before != nil:
		out.keepHeld = true
		out.facts, err = selectIDs(ctx, tx, scope, `SELECT id::text FROM onemem.memory_facts
			WHERE tenant_id = $1 AND user_id = $2 AND created_at < $3 AND statement <> '[REDACTED]'`, *sel.Before)
	default:
		return resolveMemories(ctx, tx, scope, sel, out)
	}
	return out, err
}

// resolveSession finds the session a caller names by its hub id or by its own
// session name. Names are unique per agent only, so a credential that is not
// bound to an agent can meet the same name twice; it must then use the id.
func resolveSession(ctx context.Context, tx pgx.Tx, scope domain.Scope, name string) (string, error) {
	id := ""
	if domain.IsUUID(name) {
		id = name
	}
	rows, err := tx.Query(ctx, `SELECT id::text FROM onemem.sessions
		WHERE tenant_id = $1 AND user_id = $2
		  AND (id = nullif($3, '')::uuid
		       OR ($3 = '' AND host_session_id = $4 AND ($5 = '' OR agent_id = $5)))
		LIMIT 2`, scope.TenantID, scope.UserID, id, name, scope.AgentID)
	if err != nil {
		return "", fmt.Errorf("resolve session: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	switch {
	case err != nil:
		return "", fmt.Errorf("resolve session: %w", err)
	case len(ids) == 0:
		return "", domain.ErrNotFound
	case len(ids) > 1:
		return "", fmt.Errorf("%w: several agents have a session with this name; use the session UUID", domain.ErrBadSelector)
	}
	return ids[0], nil
}

// resolveMemories handles the selectors that name memories by id or by text.
func resolveMemories(ctx context.Context, tx pgx.Tx, scope domain.Scope, sel domain.ForgetSelector, out erasure) (erasure, error) {
	register, err := registerEvents(ctx, tx, scope, sel)
	if err != nil {
		return out, err
	}
	out.events, out.facts = register, sel.FactIDs
	if sel.Query != "" {
		if out.facts, err = queryFactIDs(ctx, tx, scope, sel.Query); err != nil {
			return out, err
		}
		turns, err := queryEventIDs(ctx, tx, scope, sel.Query)
		if err != nil {
			return out, err
		}
		out.events = append(out.events, turns...)
	}
	sources, err := selectIDs(ctx, tx, scope, `SELECT DISTINCT unnest(source_event_ids)::text FROM onemem.memory_facts
		WHERE tenant_id = $1 AND user_id = $2 AND id = ANY($3::text[]::uuid[])`, validUUIDs(out.facts))
	if err != nil {
		return out, err
	}
	// The turns that produced the facts say the same thing, and recall reads turns
	// too: a fact erased alone would come back in the words of its source.
	out.events = append(out.events, sources...)
	return out, nil
}

func selectIDs(ctx context.Context, tx pgx.Tx, scope domain.Scope, query string, arg any) ([]string, error) {
	rows, err := tx.Query(ctx, query, scope.TenantID, scope.UserID, arg)
	if err != nil {
		return nil, fmt.Errorf("resolve forget selector: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("resolve forget selector: %w", err)
	}
	return ids, nil
}

// queryFactIDs resolves a semantic selector against the facts recall can
// return, including those that valid_at still reaches.
func queryFactIDs(ctx context.Context, tx pgx.Tx, scope domain.Scope, query string) ([]string, error) {
	terms := fts.Terms(query)
	if len(terms) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `
		SELECT id::text FROM onemem.memory_facts
		 WHERE tenant_id = $1 AND user_id = $2 AND tx_to IS NULL
		   AND (statement_tsv @@ to_tsquery('simple', $3)
		        OR position(lower($5) in lower(statement)) > 0)
		 ORDER BY created_at DESC
		 LIMIT $4`, scope.TenantID, scope.UserID, fts.PGQuery(terms, false), forgetQueryLimit, query)
	if err != nil {
		return nil, fmt.Errorf("resolve forget query: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// queryEventIDs finds the turns that say it themselves. Recall reads the journal,
// so a turn nothing was extracted from has to be reachable too.
func queryEventIDs(ctx context.Context, tx pgx.Tx, scope domain.Scope, query string) ([]string, error) {
	terms := fts.Terms(query)
	if len(terms) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `
		SELECT id::text FROM onemem.events
		 WHERE tenant_id = $1 AND user_id = $2 AND content_tsv @@ to_tsquery('simple', $3)
		 ORDER BY received_at DESC
		 LIMIT $4`, scope.TenantID, scope.UserID, fts.PGQuery(terms, false), forgetQueryLimit)
	if err != nil {
		return nil, fmt.Errorf("resolve forget query: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// eraseRowsBefore deletes the projections the before selector reaches by their
// own time, because it leaves the journal and so has no event ids to go by.
func eraseRowsBefore(ctx context.Context, tx pgx.Tx, e erasure, before time.Time, out *erased) error {
	const notHeld = ` AND NOT EXISTS (
		SELECT 1 FROM onemem.events ev
		 WHERE ev.tenant_id = $1 AND ev.id = event_id AND ev.privacy->>'retention_class' = 'legal_hold')`
	for _, d := range []struct {
		table, pred string
		count       *int
	}{
		{"memory_candidates", "created_at < $3", &out.candidates},
		{"episodes", "started_at < $3", &out.episodes},
		{"lessons", "created_at < $3" + notHeld, &out.lessons},
		{"decisions", "created_at < $3" + notHeld, &out.decisions},
		{"habit_observations", "created_at < $3" + notHeld, &out.habits},
		{"recall_traces", "created_at < $3", new(int)},
	} {
		n, err := deleteDerived(ctx, tx, e, d.table, d.pred, before.UTC())
		if err != nil {
			return err
		}
		*d.count += n
	}
	return nil
}

func recordForget(ctx context.Context, tx pgx.Tx, scope domain.Scope, sel domain.ForgetSelector, res domain.ForgetResult) error {
	kind, target := "event", ""
	switch {
	case sel.SessionID != "":
		kind, target = "session", sel.SessionID
	case sel.Query != "":
		kind = "query"
	case sel.Before != nil:
		kind = "before"
	case len(sel.FactIDs) > 0:
		kind, target = "fact", sel.FactIDs[0]
	default:
		target = sel.EventIDs[0]
	}
	if !domain.IsUUID(target) {
		target = ""
	}
	report := map[string]any{"tombstones": res.Tombstones, "facts_closed": res.FactsClosed,
		"candidates": res.Candidates, "derived": res.Derived}
	if _, err := tx.Exec(ctx, `
		INSERT INTO onemem.forget_requests (id, tenant_id, user_id, scope, target_id, reason, status, report, completed_at)
		VALUES ($1,$2,$3,$4,nullif($5,'')::uuid,$6,'done',$7,now())`,
		res.ReceiptID, scope.TenantID, scope.UserID, kind, target, "api forget", report); err != nil {
		return fmt.Errorf("insert forget_request: %w", err)
	}
	report["scope"] = kind
	return insertAuditTx(ctx, tx, scope, "memory.forget", "forget_request", res.ReceiptID, report)
}
