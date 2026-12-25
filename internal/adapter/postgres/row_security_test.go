package postgres

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// Tables without a tenant context: the ledger, the index settings and the identity
// tables, which only definer functions read.
var tablesWithoutTenantPolicy = []string{"schema_migrations", "index_meta", "vector_index_state", "tenant_links", "user_links", "api_tokens"}

func TestEveryTenantTableHasOnlyTheTwoPolicies(t *testing.T) {
	rows, err := testpg.SQL(t, testpg.DSN(t)).Query(`
		SELECT c.relname, c.relrowsecurity AND c.relforcerowsecurity,
		       coalesce((SELECT string_agg(p.policyname || '=' || array_to_string(p.roles, ',') || ':' || p.cmd || ':' || p.qual || '/' || p.with_check, ' ; ' ORDER BY p.policyname)
		          FROM pg_policies p WHERE p.schemaname = 'onemem' AND p.tablename = c.relname), '')
		  FROM pg_class c
		 WHERE c.relnamespace = 'onemem'::regnamespace AND c.relkind IN ('r', 'p') ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	checked := 0
	for rows.Next() {
		var table, policies string
		var forced bool
		if err := rows.Scan(&table, &forced, &policies); err != nil {
			t.Fatal(err)
		}
		if slices.Contains(tablesWithoutTenantPolicy, table) {
			continue
		}
		checked++
		column := "tenant_id"
		if table == "tenants" {
			column = "id"
		}
		own := "(" + column + " = current_tenant())" // search_path holds the schema
		want := "owner_access=onemem_owner:ALL:true/true ; tenant_isolation=public:ALL:" + own + "/" + own
		if !forced || policies != want {
			t.Errorf("%s: forced = %v, policies = %q, want %q", table, forced, policies, want)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if checked < 25 {
		t.Fatalf("checked only %d tables", checked)
	}
}

// The store always filters by tenant as well, which would hide a missing policy.
// Here the application role reads and writes whole tables without any filter.
func TestApplicationRoleSeesOnlyTheCurrentTenant(t *testing.T) {
	ctx := context.Background()
	st, dsn := newTestStore(t)
	db := testpg.SQL(t, dsn)
	const otherTenant = "00000000-0000-0000-0000-0000000000aa"
	otherUser := event.NewUUIDv7()
	if _, err := db.Exec(`INSERT INTO tenants (id, slug, name) VALUES ($1, 'other', 'Other')`, otherTenant); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO users (id, tenant_id, external_ref) VALUES ($1, $2, 'other')`, otherUser, otherTenant); err != nil {
		t.Fatal(err)
	}
	for _, scope := range []domain.Scope{testScope, {TenantID: otherTenant, UserID: otherUser}} {
		seedEveryKind(t, st, scope)
		// The application role cannot write memberships.
		if _, err := db.Exec(`INSERT INTO group_members (tenant_id, group_ref, user_id) VALUES ($1, '/1/ORG1', $2)`, scope.TenantID, scope.UserID); err != nil {
			t.Fatal(err)
		}
	}

	var tables []string
	rows, err := db.Query(`
		SELECT c.relname FROM pg_class c JOIN pg_attribute a ON a.attrelid = c.oid AND a.attname = 'tenant_id'
		 WHERE c.relnamespace = 'onemem'::regnamespace AND c.relkind = 'r' ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(tablesWithoutTenantPolicy, name) {
			tables = append(tables, name)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, "SET ROLE onemem_app"); err != nil {
		t.Fatal(err)
	}
	covered := 0
	for _, table := range tables {
		var own, foreign int
		if err := db.QueryRow(`SELECT count(*) FILTER (WHERE tenant_id = $1), count(*) FILTER (WHERE tenant_id = $2) FROM `+table,
			testTenant, otherTenant).Scan(&own, &foreign); err != nil {
			t.Fatal(err)
		}
		if own > 0 && foreign > 0 {
			covered++
		}
		var unset, seen, leaked int
		if _, err := conn.Exec(ctx, "SELECT set_config('onemem.tenant_id', '', false)"); err != nil {
			t.Fatal(err)
		}
		if err := conn.QueryRow(ctx, "SELECT count(*) FROM onemem."+table).Scan(&unset); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		if _, err := conn.Exec(ctx, "SELECT set_config('onemem.tenant_id', $1, false)", testTenant); err != nil {
			t.Fatal(err)
		}
		if err := conn.QueryRow(ctx, "SELECT count(*), count(*) FILTER (WHERE tenant_id <> $1) FROM onemem."+table, testTenant).
			Scan(&seen, &leaked); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		if unset != 0 || leaked != 0 || seen != own {
			t.Errorf("%s: %d rows without a tenant, %d of another tenant, %d of %d own", table, unset, leaked, seen, own)
		}
	}
	if covered < 16 {
		t.Fatalf("only %d of %d tables hold rows of both tenants", covered, len(tables))
	}
	if tag, err := conn.Exec(ctx, "UPDATE onemem.memory_facts SET confidence = 0 WHERE tenant_id = $1", otherTenant); err != nil || tag.RowsAffected() != 0 {
		t.Fatalf("updated %d facts of another tenant, %v", tag.RowsAffected(), err)
	}
	if _, err := conn.Exec(ctx, "INSERT INTO onemem.users (id, tenant_id, external_ref) VALUES ($1, $2, 'planted')", event.NewUUIDv7(), otherTenant); err == nil {
		t.Fatal("wrote a row into another tenant")
	}
}

func TestApplicationRoleCannotChangeHistoryOrSettings(t *testing.T) {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, testpg.DSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, "SET ROLE onemem_app"); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"UPDATE onemem.events SET content = 'edited'",
		"DELETE FROM onemem.events",
		"UPDATE onemem.audit_log SET detail = '{}'",
		"DELETE FROM onemem.audit_log",
		"DELETE FROM onemem.schema_migrations",
		"UPDATE onemem.index_meta SET embedding_dim = 1",
		"SELECT * FROM onemem.api_tokens",
		"INSERT INTO onemem.group_members (tenant_id, group_ref, user_id) SELECT tenant_id, 'g', id FROM onemem.users",
		"UPDATE onemem.group_members SET group_ref = 'g'",
		"DELETE FROM onemem.group_members",
		"UPDATE onemem.groups SET name = 'edited'",
		"DELETE FROM onemem.groups",
	} {
		if _, err := conn.Exec(ctx, statement); err == nil || !strings.Contains(err.Error(), "42501") {
			t.Errorf("%s: err = %v, want permission denied", statement, err)
		}
	}
}

// seedEveryKind writes a row to each table a user's own requests can reach.
func seedEveryKind(t *testing.T, st *Store, scope domain.Scope) {
	t.Helper()
	ctx := context.Background()
	must := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	session := event.NewUUIDv7()
	own := func(ev event.Event) event.Event {
		ev.TenantID, ev.UserID = scope.TenantID, scope.UserID
		return ev
	}
	note := own(newEvent(session, event.KindNote, "Deploys go through staging."))
	note.Extra = map[string]json.RawMessage{
		"x-exp.lesson": json.RawMessage(`{"mistake":"deployed at night","guard":"deploy before noon"}`),
	}
	turn := own(newEvent(session, event.KindTurn, "Where does Atlas deploy?"))
	turn.Extra = map[string]json.RawMessage{
		domain.EntitiesKey: json.RawMessage(`[{"kind":"project","id":"p1","name":"Atlas"}]`),
	}
	decision := own(newEvent(session, event.KindDecision, "Use PostgreSQL."))
	decision.Decision = &event.Decision{Status: "accepted"}
	_, err := st.AppendEvents(ctx, scope, []event.Event{own(newEvent(session, event.KindSessionStart, "")), note, decision, turn}, false)
	must("append", err)

	_, err = st.InsertCandidate(ctx, scope, domain.CandidateInput{Kind: "fact", DedupeKey: "k", Confidence: .5, SourceEventIDs: []string{note.EventID}})
	must("candidate", err)
	_, err = st.PutProfile(ctx, scope, domain.ProfileInput{Content: []byte("{}"), Rendered: "An deploys.", SourceEventIDs: []string{note.EventID}})
	must("profile", err)
	_, err = st.PutSkill(ctx, scope, domain.SkillInput{Name: "deploy", Description: "d", WhenToUse: "w", Content: "c", Status: "draft"})
	must("skill", err)
	sharer := scope
	sharer.CanShare, sharer.Groups = true, "/1/ORG1"
	_, err = st.PutSkill(ctx, sharer, domain.SkillInput{Name: "deploy", Description: "d", WhenToUse: "w", Content: "c",
		Owner: domain.Owner{Kind: domain.OwnerGroup, GroupRef: "/1/ORG1"}})
	must("group skill", err)
	proc, err := st.PutProcedure(ctx, scope, domain.ProcedureInput{Name: "deploy", Goal: "g", Steps: []string{"s"}, Status: "shadow"})
	must("procedure", err)
	_, err = st.StartProcedureRun(ctx, scope, domain.ProcedureRunInput{ProcedureID: proc.ID, SessionID: session})
	must("procedure run", err)
	_, err = st.ReplaceEpisodes(ctx, scope, session, []domain.EpisodeInput{{ID: event.NewUUIDv7(), SessionID: session, Goal: "g", Outcome: "succeeded", EventIDs: []string{turn.EventID}, StartedAt: time.Now(), EndedAt: time.Now()}})
	must("episode", err)
	_, err = st.EnqueueJob(ctx, scope, domain.JobInput{Kind: "extract", Trigger: "manual", SessionID: session})
	must("job", err)
	_, err = st.TakeBudget(ctx, scope, "llm", time.Now(), 1, 10)
	must("budget", err)
	must("audit", st.InsertAudit(ctx, scope, "test", "event", note.EventID, map[string]any{}))
	trace := domain.RecallTrace{ID: event.NewUUIDv7(), UserID: scope.UserID, CreatedAt: time.Now()}
	must("trace", st.SaveRecallTraces(ctx, scope.TenantID, []domain.RecallTrace{trace}, time.Hour))
	must("feedback", st.SaveRecallFeedback(ctx, scope, trace.ID, nil, "useful"))
	must("vector change", st.withTenant(ctx, scope, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO onemem.vector_outbox (fact_id, tenant_id, user_id) VALUES ($1, $2, $3)`,
			event.NewUUIDv7(), scope.TenantID, scope.UserID)
		return err
	}))
}
