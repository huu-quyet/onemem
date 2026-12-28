package postgres

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
)

// IndexMeta reads the deployment-wide vector configuration.
func (s *Store) IndexMeta(ctx context.Context) (domain.IndexMeta, error) {
	var m domain.IndexMeta
	err := s.pool.QueryRow(ctx,
		`SELECT embedding_model, embedding_dim, index_version FROM onemem.index_meta WHERE id = 'default'`).
		Scan(&m.Model, &m.Dim, &m.Version)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.IndexMeta{}, domain.ErrNotFound
	}
	if x := s.external.Load(); x != nil {
		m.Backend = x.index.Backend()
	}
	return m, err
}

// PendingEmbeddings reads the queue through the SECURITY DEFINER function: the
// app role cannot see other tenants, and the function returns coordinates only.
func (s *Store) PendingEmbeddings(ctx context.Context, limit int) ([]domain.WorkItem, error) {
	rows, err := s.pool.Query(ctx, `SELECT tenant_id, user_id, id FROM onemem.pending_work('facts', $1)`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.WorkItem
	for rows.Next() {
		var w domain.WorkItem
		if err := rows.Scan(&w.TenantID, &w.UserID, &w.FactID); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// SetFactEmbedding writes one vector under the tenant scope. The WHERE clause
// keeps a concurrent worker from overwriting a vector that already landed.
func (s *Store) SetFactEmbedding(ctx context.Context, scope domain.Scope, factID, model string, vec []float32) error {
	if scope.TenantID == "" || scope.UserID == "" {
		return errors.New("store: empty tenant scope")
	}
	if len(vec) == 0 {
		return errors.New("store: empty embedding")
	}
	lit := vectorLiteral(vec)
	return s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE onemem.memory_facts
			   SET embedding = $4::vector, embedding_model = $3, updated_at = now()
			 WHERE tenant_id = $1 AND user_id = $5 AND id = $2 AND embedding IS NULL
			   AND valid_to IS NULL AND tx_to IS NULL`,
			scope.TenantID, factID, model, lit, scope.UserID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return domain.ErrNotFound
		}
		return nil
	})
}

// deferrable maps a kind of queued row to its table.
var deferrable = map[string]string{
	domain.EmbeddingKindFact:     "memory_facts",
	domain.RegistryKindSkill:     "skills",
	domain.RegistryKindProcedure: "procedures",
	domain.RegistryKindDecision:  "decisions",
}

// DeferEmbedding takes a row that could not be embedded out of the queue for a
// while: two minutes, doubled by every failure up to about an hour. It never
// gives up, because a changed model may accept the text.
func (s *Store) DeferEmbedding(ctx context.Context, scope domain.Scope, kind, id string) error {
	table, ok := deferrable[kind]
	if !ok {
		return fmt.Errorf("store: no embeddings for kind %q", kind)
	}
	return s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			UPDATE onemem.`+table+` AS r
			   SET embed_attempts = embed_attempts + 1,
			       embed_after = now() + interval '1 minute' * power(2, least(embed_attempts + 1, 6))
			 WHERE tenant_id = $1 AND user_id IS NOT DISTINCT FROM $2::uuid AND id = $3::uuid AND embedding IS NULL`,
			scope.TenantID, userArg(scope), id)
		return err
	})
}

// FactStatement reads the text of one live fact inside the tenant scope.
func (s *Store) FactStatement(ctx context.Context, scope domain.Scope, factID string) (string, error) {
	var stmt string
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT statement FROM onemem.memory_facts
			 WHERE tenant_id = $1 AND user_id = $2 AND id = $3
			   AND valid_to IS NULL AND tx_to IS NULL`,
			scope.TenantID, scope.UserID, factID).Scan(&stmt)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", domain.ErrNotFound
	}
	return stmt, err
}

// vectorLiteral renders pgvector's text input form: [0.1,0.2,...].
func vectorLiteral(v []float32) string {
	var b strings.Builder
	b.WriteByte('[')
	for i, f := range v {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(f), 'f', -1, 32))
	}
	b.WriteByte(']')
	return b.String()
}

// EmbeddingStatus is the owner-side view of the index: how many live facts
// still lack a vector plus the current configuration.
type EmbeddingStatus struct {
	Meta    domain.IndexMeta
	Facts   int
	Missing int
}

// EmbeddingStatus counts live facts and their missing vectors. It runs as the
// owner because the count is deployment-wide; no content is returned.
func (a *Admin) EmbeddingStatus(ctx context.Context) (EmbeddingStatus, error) {
	var st EmbeddingStatus
	err := a.conn.QueryRow(ctx,
		`SELECT embedding_model, embedding_dim, index_version FROM onemem.index_meta WHERE id = 'default'`).
		Scan(&st.Meta.Model, &st.Meta.Dim, &st.Meta.Version)
	if err != nil {
		return st, fmt.Errorf("read index_meta: %w", err)
	}
	if err := a.conn.QueryRow(ctx,
		`SELECT count(*), count(*) FILTER (WHERE embedding IS NULL)
		   FROM onemem.memory_facts WHERE valid_to IS NULL AND tx_to IS NULL`).
		Scan(&st.Facts, &st.Missing); err != nil {
		return st, fmt.Errorf("count facts: %w", err)
	}
	return st, nil
}

// ErrServeRunning means a `onemem serve` process (or a migration) holds the
// database lock, so the vector schema must not change underneath it.
var ErrServeRunning = errors.New("a onemem serve process or a migration holds the database lock; stop it before embed init")

// ErrVectorsPresent means the deployment already holds vectors that the
// requested model or width would make incomparable.
var ErrVectorsPresent = errors.New("deployment already holds vectors for another model or width")

// MaxIndexedDim is the widest vector pgvector's HNSW index accepts for the
// `vector` type; a wider column could not keep facts_embedding_idx.
const MaxIndexedDim = 2000

// vectorTables are the tables with an `embedding vector(N)` column. Their
// width is one deployment-wide setting recorded in index_meta.
var vectorTables = []string{"memory_facts", "entities", "skills", "procedures", "decisions"}

// IndexInit is the outcome of SetIndexMeta.
type IndexInit struct {
	Version int64
	// Altered is true when the vector columns, their indexes and the
	// dependent view were rebuilt at the new width.
	Altered bool
	// Cleared counts the vectors dropped by a reset.
	Cleared int64
}

// SetIndexMeta records a new model and width, rebuilds the vector schema at
// that width and bumps index_version, all in one transaction:
//
//   - it takes the serve and migrate advisory locks inside the transaction, so
//     a server cannot start between the check and the DDL;
//   - it refuses when vectors exist for another model or width unless reset is
//     true, because old and new vectors would not be comparable;
//   - when any of the columns has another width it drops the indexes on
//     those columns and the v_active_facts view, alters the columns, and
//     recreates both from their captured definitions, grants and options.
func (a *Admin) SetIndexMeta(ctx context.Context, model string, dim int, reset bool) (IndexInit, error) {
	var out IndexInit
	model = strings.TrimSpace(model)
	if model == "" {
		return out, errors.New("embedding model is required")
	}
	if dim <= 0 || dim > MaxIndexedDim {
		return out, fmt.Errorf("dimension %d is outside 1..%d (pgvector HNSW limit)", dim, MaxIndexedDim)
	}
	tx, err := a.conn.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	// Advisory locks conflict across session and transaction scope, so these
	// fail while serve holds its session lock and keep a new serve (or a
	// migration) out until this transaction ends.
	for _, key := range []string{"onemem:serve", "onemem:migrate"} {
		var free bool
		if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtext($1))`, key).Scan(&free); err != nil {
			return out, fmt.Errorf("advisory lock %s: %w", key, err)
		}
		if !free {
			return out, ErrServeRunning
		}
	}
	// A backfill CLI may still be writing vectors; wait a bounded time for it
	// instead of hanging, then hold the tables until commit.
	if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '10s'`); err != nil {
		return out, err
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE onemem.memory_facts, onemem.entities, onemem.skills, onemem.procedures, onemem.decisions IN ACCESS EXCLUSIVE MODE`); err != nil {
		return out, fmt.Errorf("lock vector tables: %w", err)
	}

	var curModel string
	var curDim int
	err = tx.QueryRow(ctx, `SELECT embedding_model, embedding_dim FROM onemem.index_meta WHERE id = 'default' FOR UPDATE`).
		Scan(&curModel, &curDim)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return out, err
	}

	widths, err := vectorColumnWidths(ctx, tx)
	if err != nil {
		return out, err
	}
	needAlter := false
	for _, t := range vectorTables {
		if widths[t] != dim {
			needAlter = true
		}
	}

	var withVectors bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM onemem.memory_facts WHERE embedding IS NOT NULL)
		    OR EXISTS (SELECT 1 FROM onemem.entities     WHERE embedding IS NOT NULL)
		    OR EXISTS (SELECT 1 FROM onemem.skills       WHERE embedding IS NOT NULL)
		    OR EXISTS (SELECT 1 FROM onemem.procedures   WHERE embedding IS NOT NULL)
		    OR EXISTS (SELECT 1 FROM onemem.decisions    WHERE embedding IS NOT NULL)`).
		Scan(&withVectors); err != nil {
		return out, err
	}
	changes := dim != curDim || model != curModel || needAlter
	if withVectors && changes && !reset {
		return out, fmt.Errorf("%w (index_meta: %s, %d dimensions); pass --reset-embeddings to clear them and re-embed",
			ErrVectorsPresent, curModel, curDim)
	}
	// What the previous configuration could not embed, this one may.
	for _, t := range deferrable {
		if _, err := tx.Exec(ctx, `UPDATE onemem.`+t+` SET embed_attempts = 0, embed_after = NULL WHERE embed_after IS NOT NULL`); err != nil {
			return out, fmt.Errorf("requeue %s: %w", t, err)
		}
	}
	if reset {
		for _, t := range vectorTables {
			set := `embedding = NULL`
			if t == "memory_facts" {
				set += `, embedding_model = NULL`
			}
			tag, err := tx.Exec(ctx, `UPDATE onemem.`+t+` SET `+set+` WHERE embedding IS NOT NULL`)
			if err != nil {
				return out, fmt.Errorf("clear %s vectors: %w", t, err)
			}
			out.Cleared += tag.RowsAffected()
		}
	}
	if needAlter {
		if err := alterVectorWidth(ctx, tx, dim); err != nil {
			return out, err
		}
		out.Altered = true
	}

	err = tx.QueryRow(ctx, `
		INSERT INTO onemem.index_meta (id, embedding_model, embedding_dim, metric, index_version, updated_at)
		VALUES ('default', $1, $2, 'cosine', 2, now())
		ON CONFLICT (id) DO UPDATE
		   SET embedding_model = EXCLUDED.embedding_model,
		       embedding_dim = EXCLUDED.embedding_dim,
		       index_version = onemem.index_meta.index_version + 1,
		       updated_at = now()
		RETURNING index_version`, model, dim).Scan(&out.Version)
	if err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}

// vectorColumnWidths reads the declared width (typmod) of every embedding
// column. pgvector stores the dimension directly as the typmod.
func vectorColumnWidths(ctx context.Context, tx pgx.Tx) (map[string]int, error) {
	rows, err := tx.Query(ctx, `
		SELECT c.relname, a.atttypmod
		  FROM pg_attribute a
		  JOIN pg_class c     ON c.oid = a.attrelid
		  JOIN pg_namespace n ON n.oid = c.relnamespace
		 WHERE n.nspname = 'onemem' AND c.relname = ANY($1) AND a.attname = 'embedding' AND NOT a.attisdropped`,
		vectorTables)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]int, len(vectorTables))
	for rows.Next() {
		var table string
		var typmod int
		if err := rows.Scan(&table, &typmod); err != nil {
			return nil, err
		}
		out[table] = typmod
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, t := range vectorTables {
		if _, ok := out[t]; !ok {
			return nil, fmt.Errorf("onemem.%s has no embedding column; run migrations first", t)
		}
	}
	return out, nil
}

// alterVectorWidth rebuilds the vector columns at width dim. PostgreSQL refuses
// to change a column type under a view that selects it, and the HNSW index is
// tied to the width, so both are captured, dropped and recreated from their
// own catalog definitions (including grants and view options) in the caller's
// transaction.
func alterVectorWidth(ctx context.Context, tx pgx.Tx, dim int) error {
	// Indexes that depend on any embedding column, in creation order.
	type indexDef struct{ name, def string }
	var indexes []indexDef
	rows, err := tx.Query(ctx, `
		SELECT DISTINCT ic.oid, quote_ident(ns.nspname) || '.' || quote_ident(ic.relname), pg_get_indexdef(ic.oid)
		  FROM pg_depend d
		  JOIN pg_class ic     ON ic.oid = d.objid AND ic.relkind = 'i'
		  JOIN pg_namespace ns ON ns.oid = ic.relnamespace
		  JOIN pg_class t      ON t.oid = d.refobjid
		  JOIN pg_namespace tn ON tn.oid = t.relnamespace
		  JOIN pg_attribute a  ON a.attrelid = t.oid AND a.attnum = d.refobjsubid
		 WHERE d.classid = 'pg_class'::regclass AND d.refclassid = 'pg_class'::regclass
		   AND tn.nspname = 'onemem' AND t.relname = ANY($1) AND a.attname = 'embedding'
		 ORDER BY ic.oid`, vectorTables)
	if err != nil {
		return fmt.Errorf("read vector indexes: %w", err)
	}
	for rows.Next() {
		var oid uint32
		var d indexDef
		if err := rows.Scan(&oid, &d.name, &d.def); err != nil {
			rows.Close()
			return err
		}
		indexes = append(indexes, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	view, err := captureView(ctx, tx, "onemem", "v_active_facts")
	if err != nil {
		return err
	}

	for _, ix := range indexes {
		if _, err := tx.Exec(ctx, `DROP INDEX `+ix.name); err != nil {
			return fmt.Errorf("drop %s: %w", ix.name, err)
		}
	}
	if view != nil {
		if _, err := tx.Exec(ctx, `DROP VIEW onemem.v_active_facts`); err != nil {
			return fmt.Errorf("drop view v_active_facts: %w", err)
		}
	}
	for _, t := range vectorTables {
		stmt := fmt.Sprintf(`ALTER TABLE onemem.%s ALTER COLUMN embedding TYPE vector(%d)`, t, dim)
		if _, err := tx.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("alter onemem.%s.embedding to vector(%d): %w (rows still hold vectors of another width; pass --reset-embeddings)", t, dim, err)
		}
	}
	if view != nil {
		if err := view.recreate(ctx, tx); err != nil {
			return err
		}
	}
	for _, ix := range indexes {
		if _, err := tx.Exec(ctx, ix.def); err != nil {
			return fmt.Errorf("recreate %s: %w", ix.name, err)
		}
	}
	return nil
}

// capturedView is everything needed to recreate a view exactly: its expanded
// definition, reloptions (security_invoker) and per-role privileges.
type capturedView struct {
	qualified string
	def       string
	options   []string
	grants    []viewGrant
}

type viewGrant struct {
	role      string // empty means PUBLIC
	privilege string
}

func captureView(ctx context.Context, tx pgx.Tx, schema, name string) (*capturedView, error) {
	v := &capturedView{qualified: pgx.Identifier{schema, name}.Sanitize()}
	var oid uint32
	err := tx.QueryRow(ctx, `
		SELECT c.oid, pg_get_viewdef(c.oid), coalesce(c.reloptions, '{}')
		  FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		 WHERE n.nspname = $1 AND c.relname = $2 AND c.relkind = 'v'`, schema, name).
		Scan(&oid, &v.def, &v.options)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("capture view %s: %w", v.qualified, err)
	}
	rows, err := tx.Query(ctx, `
		SELECT CASE WHEN g.grantee = 0 THEN '' ELSE r.rolname END, g.privilege_type
		  FROM pg_class c
		  CROSS JOIN LATERAL aclexplode(c.relacl) g
		  LEFT JOIN pg_roles r ON r.oid = g.grantee
		 WHERE c.oid = $1 AND g.grantee <> c.relowner
		 ORDER BY 1, 2`, oid)
	if err != nil {
		return nil, fmt.Errorf("capture grants on %s: %w", v.qualified, err)
	}
	defer rows.Close()
	for rows.Next() {
		var g viewGrant
		if err := rows.Scan(&g.role, &g.privilege); err != nil {
			return nil, err
		}
		v.grants = append(v.grants, g)
	}
	return v, rows.Err()
}

func (v *capturedView) recreate(ctx context.Context, tx pgx.Tx) error {
	stmt := `CREATE VIEW ` + v.qualified
	if len(v.options) > 0 {
		stmt += ` WITH (` + strings.Join(v.options, ", ") + `)`
	}
	stmt += ` AS ` + strings.TrimSuffix(strings.TrimSpace(v.def), ";")
	if _, err := tx.Exec(ctx, stmt); err != nil {
		return fmt.Errorf("recreate view %s: %w", v.qualified, err)
	}
	for _, g := range v.grants {
		grantee := "PUBLIC"
		if g.role != "" {
			grantee = pgx.Identifier{g.role}.Sanitize()
		}
		// privilege_type comes from aclexplode, a fixed keyword set.
		if _, err := tx.Exec(ctx, `GRANT `+g.privilege+` ON `+v.qualified+` TO `+grantee); err != nil {
			return fmt.Errorf("restore grant %s on %s to %s: %w", g.privilege, v.qualified, grantee, err)
		}
	}
	return nil
}
