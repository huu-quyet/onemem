package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
)

// linkFactEntities writes the entity nodes a new fact mentions and its edges in
// the same transaction as the fact, so fact_graph never sees a half-linked fact.
func linkFactEntities(ctx context.Context, tx pgx.Tx, scope domain.Scope, factID string, in domain.FactInput) error {
	for _, e := range domain.FactEntities(scope.TenantID, scope.UserID, in.Subject, in.Object) {
		// The id is derived from the folded name, so a second spelling of the
		// same name lands on the existing node through the primary key.
		if _, err := tx.Exec(ctx, `
INSERT INTO onemem.entities (id, tenant_id, user_id, name, entity_type)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT DO NOTHING`,
			e.ID, scope.TenantID, scope.UserID, e.Name, e.Type); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
INSERT INTO onemem.fact_entities (tenant_id, fact_id, entity_id, role)
SELECT $1, $2, id, $3 FROM onemem.entities WHERE id = $4
ON CONFLICT DO NOTHING`,
			scope.TenantID, factID, e.Role, e.ID); err != nil {
			return err
		}
	}
	return nil
}

// pruneRedactedEntities removes what a redaction left behind in the graph:
// the subject, predicate and object of redacted facts (they repeat the
// statement), their entity edges, and entities no fact links any more. An
// entity name is derived content, so it must not outlive the facts it came
// from. Called in the same transaction as the redaction, under its tenant.
func pruneRedactedEntities(ctx context.Context, tx pgx.Tx, tenantID string) error {
	if _, err := tx.Exec(ctx, `
UPDATE onemem.memory_facts SET subject = NULL, predicate = NULL, object = NULL
 WHERE tenant_id = $1 AND statement = '[REDACTED]'
   AND (subject IS NOT NULL OR predicate IS NOT NULL OR object IS NOT NULL)`, tenantID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
DELETE FROM onemem.fact_entities fe
 USING onemem.memory_facts f
 WHERE fe.tenant_id = $1 AND f.tenant_id = $1 AND f.id = fe.fact_id
   AND f.statement = '[REDACTED]'`, tenantID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
DELETE FROM onemem.entities e
 WHERE e.tenant_id = $1
   AND NOT EXISTS (SELECT 1 FROM onemem.fact_entities fe WHERE fe.tenant_id = $1 AND fe.entity_id = e.id)`, tenantID)
	return err
}
