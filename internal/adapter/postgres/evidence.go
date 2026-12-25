package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
)

// Lock order, for every transaction that writes derived memory: session rows,
// event rows (by id), the user row, then the derived rows. A writer holds its
// source events FOR SHARE and a forget holds them FOR UPDATE, so either the
// writer sees the redaction or the forget sees the derived row.

// evidence is what a derived row takes from the journal events it cites.
type evidence struct {
	missing  bool // an id that is not in the user's journal
	redacted bool
	// latest is the newest event time, zero without events.
	latest    time.Time
	scopeKey  string
	retention string
}

func (e evidence) forgotten() bool { return e.missing || e.redacted }

// lockEvidence reads the cited events and holds them until the transaction
// ends. A malformed id cannot name an event, so it counts as missing instead of
// failing the uuid cast.
func lockEvidence(ctx context.Context, tx pgx.Tx, scope domain.Scope, ids []string) (evidence, error) {
	var out evidence
	valid := validUUIDs(ids)
	out.missing = len(valid) < distinctCount(ids)
	if len(valid) == 0 {
		return out, nil
	}
	rows, err := tx.Query(ctx, `
SELECT ts, scope_key, coalesce(privacy->>'retention_class', ''),
       content IS NOT DISTINCT FROM '[REDACTED]'
  FROM onemem.events
 WHERE tenant_id = $1 AND user_id = $2 AND id = ANY($3::text[]::uuid[])
 ORDER BY id
   FOR SHARE`, scope.TenantID, scope.UserID, valid)
	if err != nil {
		return out, fmt.Errorf("read source events: %w", err)
	}
	defer rows.Close()
	var (
		keys  []string
		found int
	)
	for rows.Next() {
		var (
			ts         time.Time
			key, class string
			redacted   bool
		)
		if err := rows.Scan(&ts, &key, &class, &redacted); err != nil {
			return out, err
		}
		found++
		keys = append(keys, key)
		out.redacted = out.redacted || redacted
		out.retention = stricterRetention(out.retention, class)
		if ts.After(out.latest) {
			out.latest = ts
		}
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	out.missing = out.missing || found < len(valid)
	out.scopeKey = domain.ResolveScopeKey(keys)
	return out, nil
}

// lockUser serializes the writers of one user's derived memory and returns the
// time of the transaction on the database clock.
func lockUser(ctx context.Context, tx pgx.Tx, scope domain.Scope) (time.Time, error) {
	var now time.Time
	err := tx.QueryRow(ctx, `
SELECT now() FROM onemem.users WHERE tenant_id = $1 AND id = $2 FOR NO KEY UPDATE`, scope.TenantID, scope.UserID).Scan(&now)
	if errors.Is(err, pgx.ErrNoRows) {
		return now, domain.ErrNotFound
	}
	return now, err
}

// stricterRetention picks the class of a row that rests on two sources. A hold
// must survive, and short-lived text must not outlive its window by being
// repeated in an ordinary turn.
func stricterRetention(a, b string) string {
	rank := map[string]int{"legal_hold": 3, "short": 2, "standard": 1}
	if rank[b] > rank[a] {
		return b
	}
	return a
}

// validUUIDs returns the distinct well-formed ids.
func validUUIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, dup := seen[id]; dup || !domain.IsUUID(id) {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}
