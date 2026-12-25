package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"strings"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/platform/crypto"
)

// jb marshals a nullable JSON field: nil stays SQL NULL, which the schema's
// jsonb_typeof checks require.
func jb[T any](v *T) any {
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return string(b)
}

// AppendEvents writes one batch atomically. An event id that is already stored
// with the same content is reported as a duplicate; with other content it is
// domain.ErrEventConflict. A conflict rolls the whole batch back.
func (s *Store) AppendEvents(ctx context.Context, scope domain.Scope, evs []event.Event, replay bool) (domain.Receipt, error) {
	var receipt domain.Receipt
	if len(evs) == 0 {
		return receipt, nil
	}
	if len(evs) > 100 {
		return receipt, fmt.Errorf("store: batch of %d exceeds 100 events", len(evs))
	}
	for i := range evs {
		if evs[i].TenantID != scope.TenantID {
			return receipt, fmt.Errorf("store: event %d has foreign tenant", i)
		}
		if evs[i].SessionID != evs[0].SessionID {
			return receipt, domain.ErrMixedSessions
		}
		if scope.UserID != "" && evs[i].UserID != scope.UserID {
			return receipt, fmt.Errorf("store: event %d has foreign user", i)
		}
		if evs[i].BranchID != "" && evs[i].BranchID != event.ZeroBranchID {
			return receipt, fmt.Errorf("store: event %d has nonzero branch_id", i)
		}
	}

	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		var err error
		receipt, err = s.appendEvents(ctx, tx, scope, evs)
		return err
	})
	if err != nil {
		return domain.Receipt{}, err
	}
	return receipt, nil
}

// appendEvents writes a validated batch on the caller's transaction.
func (s *Store) appendEvents(ctx context.Context, tx pgx.Tx, scope domain.Scope, evs []event.Event) (domain.Receipt, error) {
	var receipt domain.Receipt
	// The session row is locked first. Reading the stored ids before that let two
	// copies of one retry both see "new" and then fail on seq.
	lastSeq, err := ensureSession(ctx, tx, scope, &evs[0])
	if err != nil {
		return receipt, err
	}
	var now time.Time
	if projects(evs) {
		if now, err = lockUser(ctx, tx, scope); err != nil {
			return receipt, err
		}
	}
	stored, err := storedEvents(ctx, tx, scope, evs)
	if err != nil {
		return receipt, err
	}
	// The new events go in with one round trip. The rows derived from them
	// follow, because they read and lock the stored event.
	var (
		batch pgx.Batch
		fresh []*event.Event
	)
	for i := range evs {
		ev := &evs[i]
		if prev, dup := stored[ev.EventID]; dup {
			if !prev.same(ev) {
				return receipt, domain.ErrEventConflict
			}
			receipt.Duplicates = append(receipt.Duplicates, domain.AcceptedEvent{EventID: ev.EventID, Seq: prev.seq})
			continue
		}
		seq := lastSeq + 1
		if ev.Seq != nil {
			if *ev.Seq <= lastSeq {
				return receipt, domain.ErrSeqConflict
			}
			seq = *ev.Seq
		}
		if err := s.queueEvent(&batch, ev, seq, scope.TenantID); err != nil {
			return receipt, err
		}
		lastSeq = seq
		ev.Seq = &seq
		stored[ev.EventID] = newStoredEvent(ev, seq)
		receipt.Accepted = append(receipt.Accepted, domain.AcceptedEvent{EventID: ev.EventID, Seq: seq})
		fresh = append(fresh, ev)
	}
	if err := tx.SendBatch(ctx, &batch).Close(); err != nil {
		return receipt, mapError(err)
	}

	curated := map[string]any{}
	for _, ev := range fresh {
		if err := projectHabits(ctx, tx, scope, ev); err != nil {
			return receipt, err
		}
		if ev.Kind == event.KindNote {
			if err := projectNote(ctx, tx, scope, ev, now); err != nil {
				return receipt, err
			}
		}
		if ev.Kind == event.KindDecision {
			if err := projectDecision(ctx, tx, scope, ev); err != nil {
				return receipt, err
			}
		}
		if ev.Kind == event.KindNote || ev.Kind == event.KindDecision {
			if err := projectLesson(ctx, tx, scope, ev); err != nil {
				return receipt, err
			}
		}
		if ev.Kind == event.KindNote || ev.Kind == event.KindDecision {
			n, _ := curated[string(ev.Kind)].(int)
			curated[string(ev.Kind)] = n + 1
		}
	}
	// The audit chain is locked last, so writers of one tenant wait for each other
	// as briefly as possible.
	if len(curated) > 0 {
		if err := bumpEpoch(ctx, tx, scope, "epoch_hot", 1); err != nil {
			return receipt, err
		}
		if err := insertAuditTx(ctx, tx, scope, "memory.curate", "session", evs[0].SessionID, curated); err != nil {
			return receipt, err
		}
	}
	return receipt, nil
}

// projects reports whether the batch writes facts, decisions or lessons. Other
// events do not, and must not wait for the user's other writers.
func projects(evs []event.Event) bool {
	for i := range evs {
		if evs[i].Kind == event.KindNote || evs[i].Kind == event.KindDecision {
			return true
		}
	}
	return false
}

// storedEvent is what decides whether a repeated event id is a retry.
type storedEvent struct {
	seq                 int64
	session, kind, role string
	content             *string
	redacted            bool
}

func newStoredEvent(ev *event.Event, seq int64) storedEvent {
	return storedEvent{seq: seq, session: ev.SessionID, kind: string(ev.Kind), role: string(ev.Role), content: ev.Content}
}

// same compares only what a faithful retry repeats. The hub fills in a missing
// ts on every request, so ts may differ; a redacted event has no text left to
// compare, and sending it again must not fail or bring it back.
func (e storedEvent) same(ev *event.Event) bool {
	if e.session != ev.SessionID || e.kind != string(ev.Kind) || e.role != string(ev.Role) {
		return false
	}
	if e.redacted {
		return true
	}
	if e.content == nil || ev.Content == nil {
		return e.content == ev.Content
	}
	return *e.content == *ev.Content
}

func storedEvents(ctx context.Context, tx pgx.Tx, scope domain.Scope, evs []event.Event) (map[string]storedEvent, error) {
	ids := make([]string, len(evs))
	for i := range evs {
		ids[i] = evs[i].EventID
	}
	rows, err := tx.Query(ctx, `
		SELECT id::text, seq, session_id::text, kind, coalesce(role, ''), content,
		       coalesce((privacy->>'redacted')::boolean, false)
		  FROM onemem.events WHERE tenant_id = $1 AND id = ANY($2::text[]::uuid[])`,
		scope.TenantID, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]storedEvent{}
	for rows.Next() {
		var id string
		var e storedEvent
		if err := rows.Scan(&id, &e.seq, &e.session, &e.kind, &e.role, &e.content, &e.redacted); err != nil {
			return nil, err
		}
		out[id] = e
	}
	return out, rows.Err()
}

// ensureSession creates the session on session_start (idempotently by
// host session id) or locks the existing row and returns last_seq.
func ensureSession(ctx context.Context, tx pgx.Tx, scope domain.Scope, ev *event.Event) (int64, error) {
	if ev.Kind == event.KindSessionStart {
		host := ev.Provenance.HostSessionID
		if host == "" {
			host = ev.SessionID
		}
		source := string(event.SourceStartup)
		cwd, model := "", ""
		var parent any
		if ev.Session != nil {
			if ev.Session.Source != "" {
				source = string(ev.Session.Source)
			}
			cwd, model = ev.Session.Cwd, ev.Session.Model
			if ev.Session.ParentSessionID != "" {
				parent = ev.Session.ParentSessionID
			}
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO onemem.agents (tenant_id, agent_key, name, adapter)
			VALUES ($1, $2, $2, $2) ON CONFLICT DO NOTHING`, scope.TenantID, ev.AgentID); err != nil {
			return 0, err
		}
		var id string
		var last int64
		err := tx.QueryRow(ctx, `
			INSERT INTO onemem.sessions
			  (id, tenant_id, user_id, agent_id, host_session_id, parent_session_id,
			   source, status, cwd, model, started_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, 'active', $8, $9, $10::timestamptz)
			ON CONFLICT (tenant_id, user_id, agent_id, host_session_id)
			DO UPDATE SET updated_at = now()
			RETURNING id::text, last_seq`,
			ev.SessionID, scope.TenantID, ev.UserID, ev.AgentID, host, parent,
			source, cwd, model, ev.Ts).Scan(&id, &last)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.ConstraintName == "sessions_pkey" {
			// The id belongs to another user's session, or to another host session.
			return 0, domain.ErrSessionMismatch
		}
		if err != nil {
			return 0, mapError(err)
		}
		if id != ev.SessionID {
			return 0, domain.ErrSessionMismatch
		}
		return last, nil
	}

	var last int64
	err := tx.QueryRow(ctx,
		`SELECT last_seq FROM onemem.sessions WHERE tenant_id = $1 AND user_id = $2 AND id = $3 FOR NO KEY UPDATE`,
		scope.TenantID, scope.UserID, ev.SessionID).Scan(&last)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, domain.ErrUnknownSession
	}
	return last, err
}

// queueEvent adds the insert of one event to the batch.
func (s *Store) queueEvent(batch *pgx.Batch, ev *event.Event, seq int64, tenantID string) error {
	var contentBytes any
	if ev.Content != nil {
		n := len(*ev.Content)
		contentBytes = n
	}
	var causedBy any
	if ev.CausedBy != nil {
		causedBy = *ev.CausedBy
	}
	var extra any
	if len(ev.Extra) > 0 {
		b, err := json.Marshal(ev.Extra)
		if err != nil {
			return err
		}
		extra = string(b)
		if s.keyring != nil {
			sealed, err := s.keyring.Seal(tenantID, "events.extra", b)
			if err != nil {
				return err
			}
			quoted, err := json.Marshal(sealed)
			if err != nil {
				return err
			}
			extra = string(quoted)
		}
	}

	tool, tokens, session := jb(ev.Tool), jb(ev.Tokens), jb(ev.Session)
	compaction, decision, note := jb(ev.Compaction), jb(ev.Decision), jb(ev.Note)
	ref, privacy := jb(ev.ContentRef), jb(ev.Privacy)

	batch.Queue(`
		INSERT INTO onemem.events (
		  id, tenant_id, user_id, agent_id, session_id, branch_id, seq, kind, role, ts,
		  content, content_ref, content_bytes, content_sha256, content_truncated,
		  tool, tokens, session, compaction, decision, note,
		  provenance, privacy, caused_by, extra, turn_id, run_id, parent_run_id, scope_key)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::timestamptz,
		  $11, $12::jsonb, $13, NULL, $14,
		  $15::jsonb, $16::jsonb, $17::jsonb, $18::jsonb, $19::jsonb, $20::jsonb,
		  $21::jsonb, $22::jsonb, $23, $24::jsonb, $25, $26, $27, $28)`,
		ev.EventID, ev.TenantID, ev.UserID, ev.AgentID, ev.SessionID, branchID(ev), seq,
		string(ev.Kind), roleArg(ev), ev.Ts,
		ev.Content, ref, contentBytes, ev.ContentTruncated,
		tool, tokens, session, compaction, decision, note,
		jb(&ev.Provenance), privacy, causedBy, extra,
		nullable(ev.TurnID), nullable(ev.RunID), nullable(ev.ParentRunID), domain.EventScopeKey(ev))
	return nil
}

func branchID(ev *event.Event) string {
	if ev.BranchID == "" {
		return event.ZeroBranchID
	}
	return ev.BranchID
}

func roleArg(ev *event.Event) any {
	if ev.Role == "" {
		return nil
	}
	return string(ev.Role)
}

// GetSession reads one session.
func (s *Store) GetSession(ctx context.Context, scope domain.Scope, sessionID string) (domain.Session, error) {
	var out domain.Session
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		return scanSession(tx.QueryRow(ctx, sessionSelect+` WHERE tenant_id = $1 AND id = $2 AND user_id = $3`,
			scope.TenantID, sessionID, scope.UserID), &out)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Session{}, domain.ErrNotFound
	}
	return out, err
}

const sessionSelect = `
	SELECT id::text, tenant_id::text, user_id::text, agent_id, host_session_id,
	       coalesce(parent_session_id::text, ''), source, status, coalesce(cwd, ''),
	       coalesce(model, ''), last_seq, started_at, ended_at
	FROM onemem.sessions`

type rowScanner interface{ Scan(dest ...any) error }

func scanSession(row rowScanner, out *domain.Session) error {
	return row.Scan(&out.ID, &out.TenantID, &out.UserID, &out.AgentID, &out.HostSessionID,
		&out.ParentSessionID, &out.Source, &out.Status, &out.Cwd, &out.Model,
		&out.LastSeq, &out.StartedAt, &out.EndedAt)
}

const eventColumns = `
	SELECT id::text, tenant_id::text, user_id::text, agent_id, session_id::text,
	       branch_id::text, seq, kind, role, ts, content, content_ref,
	       content_truncated, tool, tokens, session, compaction, decision, note,
	       provenance, privacy, caused_by::text, extra,
	       coalesce(turn_id, ''), coalesce(run_id, ''), coalesce(parent_run_id, '')
	  FROM onemem.events`

// EventsBySession returns the journal slice for one session in seq order.
func (s *Store) EventsBySession(ctx context.Context, scope domain.Scope, sessionID string) ([]event.Event, error) {
	var out []event.Event
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		var err error
		out, err = s.eventsBySession(ctx, tx, scope, sessionID)
		return err
	})
	return out, err
}

func (s *Store) eventsBySession(ctx context.Context, tx pgx.Tx, scope domain.Scope, sessionID string) ([]event.Event, error) {
	rows, err := tx.Query(ctx, eventColumns+`
		WHERE tenant_id = $1 AND session_id = $2 AND user_id = $3
		ORDER BY seq`, scope.TenantID, sessionID, scope.UserID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []event.Event
	for rows.Next() {
		ev, err := s.scanEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

func (s *Store) scanEvent(row rowScanner) (event.Event, error) {
	var (
		ev                          event.Event
		id, tenant, user, agent     string
		session, branch, kind       string
		role                        *string
		seq                         int64
		ts                          time.Time
		content, causedBy           *string
		ref, tool, tokens, sessBlob []byte
		compact, decision, noteBlob []byte
		prov, privacy, extra        []byte
		truncated                   bool
		turn, run, parentRun        string
	)
	if err := row.Scan(&id, &tenant, &user, &agent, &session, &branch, &seq, &kind, &role, &ts,
		&content, &ref, &truncated, &tool, &tokens, &sessBlob, &compact, &decision, &noteBlob,
		&prov, &privacy, &causedBy, &extra, &turn, &run, &parentRun); err != nil {
		return ev, err
	}
	ev = event.Event{
		SchemaVersion:    1,
		EventID:          id,
		TenantID:         tenant,
		UserID:           user,
		AgentID:          agent,
		SessionID:        session,
		BranchID:         branch,
		Seq:              &seq,
		TurnID:           turn,
		RunID:            run,
		ParentRunID:      parentRun,
		Ts:               ts.UTC().Format(time.RFC3339Nano),
		Kind:             event.Kind(kind),
		Content:          content,
		ContentTruncated: truncated,
		CausedBy:         causedBy,
	}
	if role != nil {
		ev.Role = event.Role(*role)
	}
	if len(ref) > 0 {
		var v event.ContentRef
		if err := json.Unmarshal(ref, &v); err != nil {
			return ev, err
		}
		ev.ContentRef = &v
	}
	if len(tool) > 0 {
		var v event.Tool
		if err := json.Unmarshal(tool, &v); err != nil {
			return ev, err
		}
		ev.Tool = &v
	}
	if len(tokens) > 0 {
		var v event.Tokens
		if err := json.Unmarshal(tokens, &v); err != nil {
			return ev, err
		}
		ev.Tokens = &v
	}
	if len(sessBlob) > 0 {
		var v event.Session
		if err := json.Unmarshal(sessBlob, &v); err != nil {
			return ev, err
		}
		ev.Session = &v
	}
	if len(compact) > 0 {
		var v event.Compaction
		if err := json.Unmarshal(compact, &v); err != nil {
			return ev, err
		}
		ev.Compaction = &v
	}
	if len(decision) > 0 {
		var v event.Decision
		if err := json.Unmarshal(decision, &v); err != nil {
			return ev, err
		}
		ev.Decision = &v
	}
	if len(noteBlob) > 0 {
		var v event.Note
		if err := json.Unmarshal(noteBlob, &v); err != nil {
			return ev, err
		}
		ev.Note = &v
	}
	if len(prov) > 0 {
		if err := json.Unmarshal(prov, &ev.Provenance); err != nil {
			return ev, err
		}
	}
	if len(privacy) > 0 {
		var v event.Privacy
		if err := json.Unmarshal(privacy, &v); err != nil {
			return ev, err
		}
		ev.Privacy = &v
	}
	if len(extra) > 0 {
		raw := extra
		if s.keyring != nil {
			var sealed string
			if err := json.Unmarshal(extra, &sealed); err == nil && strings.HasPrefix(sealed, crypto.Prefix) {
				plain, _, err := s.keyring.Open(tenant, "events.extra", sealed)
				if err != nil {
					return ev, err
				}
				raw = plain
			}
		}
		if err := json.Unmarshal(raw, &ev.Extra); err != nil {
			return ev, err
		}
	}
	return ev, nil
}
