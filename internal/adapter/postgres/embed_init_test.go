package postgres

import (
	"context"
	"errors"
	"sort"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// TestEmbedInitRebuildsTheVectorSchema drives `embed init` against a real
// database: the vector columns, the HNSW index and the v_active_facts view move
// to the new width in one transaction, grants and view options survive, a
// live serve lock or existing vectors refuse the change, and vector recall
// works at both widths.
func TestEmbedInitRebuildsTheVectorSchema(t *testing.T) {
	ctx := context.Background()
	dsn := testpg.DSN(t)

	admin, err := OpenAdmin(ctx, dsn)
	if err != nil {
		t.Fatalf("open admin: %v", err)
	}
	defer admin.Close(ctx)

	before := readIndexMeta(t, dsn)
	if before.Dim != 1024 {
		t.Fatalf("fresh deployment dim = %d, want the 1024 default", before.Dim)
	}
	// Whatever happens below, leave the shared test database at its default.
	// The cleanup opens its own connection: the deferred Close above runs first.
	t.Cleanup(func() {
		restore, err := OpenAdmin(context.Background(), dsn)
		if err != nil {
			t.Errorf("restore index meta: %v", err)
			return
		}
		defer restore.Close(context.Background())
		if _, err := restore.SetIndexMeta(context.Background(), before.Model, before.Dim, true); err != nil {
			t.Errorf("restore index meta: %v", err)
		}
	})
	grantsBefore := viewGrants(t, dsn)
	if len(grantsBefore) == 0 {
		t.Fatal("v_active_facts has no grants before the change; the test cannot prove they survive")
	}

	scope := domain.Scope{TenantID: auth.SeedTenantID, UserID: auth.SeedUserID}
	insertVectorFact(t, dsn, scope, "fact at 1024", unitVector(1024))
	assertVectorRecall(t, dsn, scope, unitVector(1024), "fact at 1024")

	// Existing vectors of another width refuse the change without a reset.
	if _, err := admin.SetIndexMeta(ctx, "other-model", 768, false); !errors.Is(err, ErrVectorsPresent) {
		t.Fatalf("init over existing vectors: err = %v, want ErrVectorsPresent", err)
	}
	assertWidths(t, dsn, 1024)

	// A live server refuses the change even with a reset.
	lock, err := AcquireServeLock(ctx, dsn)
	if err != nil {
		t.Fatalf("serve lock: %v", err)
	}
	_, err = admin.SetIndexMeta(ctx, "other-model", 768, true)
	_ = lock.Close()
	if !errors.Is(err, ErrServeRunning) {
		t.Fatalf("init under serve lock: err = %v, want ErrServeRunning", err)
	}
	assertWidths(t, dsn, 1024)

	res, err := admin.SetIndexMeta(ctx, "other-model", 768, true)
	if err != nil {
		t.Fatalf("init 768: %v", err)
	}
	if !res.Altered || res.Version <= before.Version {
		t.Fatalf("init 768 result = %+v (version before %d)", res, before.Version)
	}
	// The reset must have cleared the 1024 vector. The row is checked rather
	// than trusted: a test in another package sharing this database may have
	// truncated it in between, in which case there was nothing to clear.
	if survived, cleared := factVectorState(t, dsn, "fact at 1024"); survived {
		if !cleared || res.Cleared < 1 {
			t.Fatalf("reset left the 1024 vector in place: cleared=%t result=%+v", cleared, res)
		}
	} else {
		t.Log("the 1024 fact vanished before the reset (shared database truncated concurrently); Cleared not asserted")
	}
	assertWidths(t, dsn, 768)
	assertHNSW(t, dsn)
	if got := viewGrants(t, dsn); strings.Join(got, ";") != strings.Join(grantsBefore, ";") {
		t.Fatalf("view grants changed: before %v after %v", grantsBefore, got)
	}
	assertSecurityInvoker(t, dsn)
	if meta := readIndexMeta(t, dsn); meta.Dim != 768 || meta.Model != "other-model" {
		t.Fatalf("index_meta = %+v", meta)
	}
	insertVectorFact(t, dsn, scope, "fact at 768", unitVector(768))
	assertVectorRecall(t, dsn, scope, unitVector(768), "fact at 768")

	// And back to the default width.
	res, err = admin.SetIndexMeta(ctx, before.Model, 1024, true)
	if err != nil {
		t.Fatalf("init back to 1024: %v", err)
	}
	if !res.Altered {
		t.Fatalf("init back to 1024 did not alter: %+v", res)
	}
	assertWidths(t, dsn, 1024)
	assertHNSW(t, dsn)
	insertVectorFact(t, dsn, scope, "fact back at 1024", unitVector(1024))
	assertVectorRecall(t, dsn, scope, unitVector(1024), "fact back at 1024")

	// Same model and width over existing vectors is a harmless re-init.
	res2, err := admin.SetIndexMeta(ctx, before.Model, 1024, false)
	if err != nil {
		t.Fatalf("re-init same width: %v", err)
	}
	if res2.Altered || res2.Cleared != 0 || res2.Version != res.Version+1 {
		t.Fatalf("re-init result = %+v after %+v", res2, res)
	}
}

func unitVector(dim int) []float32 {
	v := make([]float32, dim)
	v[0] = 1
	return v
}

func readIndexMeta(t *testing.T, dsn string) domain.IndexMeta {
	t.Helper()
	st, err := Open(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	meta, err := st.IndexMeta(context.Background())
	if err != nil {
		t.Fatalf("index meta: %v", err)
	}
	return meta
}

// insertVectorFact writes through a fresh app pool: a pool opened before the
// DDL may hold statement descriptions of the old view.
func insertVectorFact(t *testing.T, dsn string, scope domain.Scope, statement string, vec []float32) {
	t.Helper()
	ctx := context.Background()
	st, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	if err := st.withTenant(ctx, scope, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO onemem.memory_facts
			  (id, tenant_id, user_id, agent_id, scope, kind, statement, confidence, valid_from, source_event_ids, embedding)
			VALUES (gen_random_uuid(), $1::uuid, $2::uuid, 'claude-code', 'user', 'fact', $3, 0.9, now(), '{}'::uuid[], $4::vector)`,
			scope.TenantID, scope.UserID, statement, vectorLiteral(vec))
		return err
	}); err != nil {
		t.Fatalf("insert %q: %v", statement, err)
	}
}

func assertVectorRecall(t *testing.T, dsn string, scope domain.Scope, query []float32, want string) {
	t.Helper()
	ctx := context.Background()
	st, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	hits, err := st.RecallFactsVector(ctx, scope, domain.Query{Limit: 5}, query)
	if err != nil {
		t.Fatalf("vector recall at %d: %v", len(query), err)
	}
	for _, h := range hits {
		if h.Statement == want {
			return
		}
	}
	t.Fatalf("vector recall at %d: %q not among %d hits", len(query), want, len(hits))
}

// factVectorState reports whether a fact with this statement exists and, if
// so, whether its vector and embedding model were cleared.
func factVectorState(t *testing.T, dsn, statement string) (exists, cleared bool) {
	t.Helper()
	ownerQuery(t, dsn, func(conn *pgx.Conn) {
		var withVector int
		var rows int
		if err := conn.QueryRow(context.Background(), `
			SELECT count(*), count(*) FILTER (WHERE embedding IS NOT NULL OR embedding_model IS NOT NULL)
			  FROM onemem.memory_facts WHERE statement = $1`, statement).Scan(&rows, &withVector); err != nil {
			t.Fatalf("fact state: %v", err)
		}
		exists, cleared = rows > 0, withVector == 0
	})
	return exists, cleared
}

func ownerQuery(t *testing.T, dsn string, fn func(conn *pgx.Conn)) {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer conn.Close(context.Background())
	fn(conn)
}

func assertWidths(t *testing.T, dsn string, want int) {
	t.Helper()
	ownerQuery(t, dsn, func(conn *pgx.Conn) {
		for _, table := range vectorTables {
			var typmod int
			if err := conn.QueryRow(context.Background(), `
				SELECT atttypmod FROM pg_attribute
				 WHERE attrelid = ('onemem.' || $1)::regclass AND attname = 'embedding'`, table).Scan(&typmod); err != nil {
				t.Fatalf("typmod %s: %v", table, err)
			}
			if typmod != want {
				t.Fatalf("onemem.%s.embedding width = %d, want %d", table, typmod, want)
			}
		}
		var viewWidth int
		if err := conn.QueryRow(context.Background(), `
			SELECT atttypmod FROM pg_attribute
			 WHERE attrelid = 'onemem.v_active_facts'::regclass AND attname = 'embedding'`).Scan(&viewWidth); err != nil {
			t.Fatalf("view typmod: %v", err)
		}
		if viewWidth != want {
			t.Fatalf("v_active_facts.embedding width = %d, want %d", viewWidth, want)
		}
	})
}

func assertHNSW(t *testing.T, dsn string) {
	t.Helper()
	ownerQuery(t, dsn, func(conn *pgx.Conn) {
		var def string
		if err := conn.QueryRow(context.Background(),
			`SELECT pg_get_indexdef('onemem.facts_embedding_idx'::regclass)`).Scan(&def); err != nil {
			t.Fatalf("facts_embedding_idx: %v", err)
		}
		if !strings.Contains(def, "hnsw") || !strings.Contains(def, "vector_cosine_ops") {
			t.Fatalf("facts_embedding_idx = %s", def)
		}
	})
}

func assertSecurityInvoker(t *testing.T, dsn string) {
	t.Helper()
	ownerQuery(t, dsn, func(conn *pgx.Conn) {
		var opts []string
		if err := conn.QueryRow(context.Background(),
			`SELECT coalesce(reloptions, '{}') FROM pg_class WHERE oid = 'onemem.v_active_facts'::regclass`).Scan(&opts); err != nil {
			t.Fatalf("view options: %v", err)
		}
		if !strings.Contains(strings.Join(opts, ","), "security_invoker=true") {
			t.Fatalf("v_active_facts options = %v, want security_invoker=true", opts)
		}
	})
}

func viewGrants(t *testing.T, dsn string) []string {
	t.Helper()
	var out []string
	ownerQuery(t, dsn, func(conn *pgx.Conn) {
		rows, err := conn.Query(context.Background(), `
			SELECT grantee || ':' || privilege_type
			  FROM information_schema.role_table_grants
			 WHERE table_schema = 'onemem' AND table_name = 'v_active_facts'
			   AND grantee <> (SELECT pg_get_userbyid(relowner) FROM pg_class WHERE oid = 'onemem.v_active_facts'::regclass)`)
		if err != nil {
			t.Fatalf("grants: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
			var g string
			if err := rows.Scan(&g); err != nil {
				t.Fatalf("scan grant: %v", err)
			}
			out = append(out, g)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("grants: %v", err)
		}
	})
	sort.Strings(out)
	return out
}
