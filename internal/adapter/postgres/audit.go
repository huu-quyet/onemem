package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/audit"
)

// InsertAudit appends an audit row without content or credentials.
func (s *Store) InsertAudit(ctx context.Context, scope domain.Scope, action, targetType, targetID string, detail map[string]any) error {
	return s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		return insertAuditTx(ctx, tx, scope, action, targetType, targetID, detail)
	})
}

func insertAuditTx(ctx context.Context, tx pgx.Tx, scope domain.Scope, action, targetType, targetID string, detail map[string]any) error {
	if scope.ServiceID != "" {
		detail = maps.Clone(detail)
		if detail == nil {
			detail = map[string]any{}
		}
		detail["service_id"] = scope.ServiceID
	}
	return appendAuditTx(ctx, tx, scope.TenantID, "user", scope.UserID, action, targetType, targetID, detail)
}

// appendAuditTx appends one linked row to the tenant's audit chain. The
// advisory lock serializes chain writers for a tenant for the rest of the
// transaction, so chain_seq is gap-free and prev_hash is the true predecessor.
func appendAuditTx(ctx context.Context, tx pgx.Tx, tenantID, actorType, actorID, action, targetType, targetID string, detail map[string]any) error {
	if tenantID == "" {
		return errors.New("audit: empty tenant")
	}
	if actorType == "" {
		actorType = "user"
	}
	raw, err := json.Marshal(detail)
	if err != nil {
		return fmt.Errorf("audit detail: %w", err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('audit:' || $1))`, tenantID); err != nil {
		return fmt.Errorf("lock audit chain: %w", err)
	}
	var seq int64
	var prev string
	if err := tx.QueryRow(ctx, `
		SELECT coalesce(max(chain_seq), 0),
		       coalesce((SELECT hash FROM onemem.audit_log
		                  WHERE tenant_id = $1 AND hash IS NOT NULL
		                  ORDER BY chain_seq DESC LIMIT 1), $2)
		  FROM onemem.audit_log
		 WHERE tenant_id = $1`,
		tenantID, audit.Genesis(tenantID)).Scan(&seq, &prev); err != nil {
		return fmt.Errorf("read audit head: %w", err)
	}
	row := audit.Row{
		Seq: seq + 1, TenantID: tenantID, ActorType: actorType, ActorID: actorID,
		Action: action, TargetType: targetType, TargetID: targetID,
		Detail: raw, At: at, PrevHash: prev,
	}
	hash, err := audit.Hash(row)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO onemem.audit_log
		  (tenant_id, actor_type, actor_id, action, target_type, target_id, detail,
		   created_at, chain_seq, prev_hash, hash)
		VALUES ($1, $2, $3, $4, nullif($5,''), nullif($6,''), $7::jsonb, $8, $9, $10, $11)`,
		tenantID, actorType, actorID, action, targetType, targetID, string(raw), at, row.Seq, prev, hash); err != nil {
		return fmt.Errorf("insert audit: %w", err)
	}
	return nil
}

const auditChainQuery = `
	SELECT chain_seq, tenant_id::text, actor_type, actor_id, action,
	       coalesce(target_type, ''), coalesce(target_id, ''),
	       coalesce(detail::text, 'null'), created_at,
	       coalesce(prev_hash, ''), coalesce(hash, '')
	  FROM onemem.audit_log
	 WHERE tenant_id = $1 AND hash IS NOT NULL
	 ORDER BY chain_seq`

func scanAuditRows(rows pgx.Rows) ([]audit.Row, error) {
	defer rows.Close()
	var out []audit.Row
	for rows.Next() {
		var r audit.Row
		var detail string
		if err := rows.Scan(&r.Seq, &r.TenantID, &r.ActorType, &r.ActorID, &r.Action,
			&r.TargetType, &r.TargetID, &detail, &r.At, &r.PrevHash, &r.Hash); err != nil {
			return nil, err
		}
		r.Detail = json.RawMessage(detail)
		out = append(out, r)
	}
	return out, rows.Err()
}

// AuditChain returns the tenant's linked audit rows in chain order. Rows that
// predate the chain (no hash) are omitted.
func (s *Store) AuditChain(ctx context.Context, tenantID string) ([]audit.Row, error) {
	var out []audit.Row
	err := s.withTenant(ctx, domain.Scope{TenantID: tenantID}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, auditChainQuery, tenantID)
		if err != nil {
			return err
		}
		out, err = scanAuditRows(rows)
		return err
	})
	return out, err
}

// AppendAudit appends an audit row as the owner connection, for administrative
// actions such as token rotation that run outside a tenant transaction.
func (a *Admin) AppendAudit(ctx context.Context, tenantID, actorType, actorID, action, targetType, targetID string, detail map[string]any) error {
	tx, err := a.conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := appendAuditTx(ctx, tx, tenantID, actorType, actorID, action, targetType, targetID, detail); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// AuditChain returns the tenant's linked audit rows as the owner connection.
func (a *Admin) AuditChain(ctx context.Context, tenantID string) ([]audit.Row, error) {
	rows, err := a.conn.Query(ctx, auditChainQuery, tenantID)
	if err != nil {
		return nil, err
	}
	return scanAuditRows(rows)
}

// TenantIDBySlug resolves a tenant slug to its id.
func (a *Admin) TenantIDBySlug(ctx context.Context, slug string) (string, error) {
	var id string
	err := a.conn.QueryRow(ctx, `SELECT id::text FROM onemem.tenants WHERE slug = $1`, slug).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("tenant %q not found", slug)
	}
	return id, err
}
