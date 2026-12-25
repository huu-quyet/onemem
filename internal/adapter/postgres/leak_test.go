package postgres

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// TestCrossTenantLeak10k seeds two tenants with similar facts and runs 10,000
// recall queries alternating tenants. Any foreign fact is a hard failure.
func TestCrossTenantLeak10k(t *testing.T) {
	ctx := context.Background()
	dsn := testpg.DSN(t)

	admin, err := OpenAdmin(ctx, dsn)
	if err != nil {
		t.Fatalf("admin: %v", err)
	}
	defer admin.Close(ctx)

	type tenant struct {
		id, user, session string
		marker            string
		scope             domain.Scope
	}
	var ts []tenant
	for i := 0; i < 2; i++ {
		slug := fmt.Sprintf("leak-%d-%s", i, strings.ReplaceAll(uuid.NewString(), "-", "")[:8])
		tid, err := admin.CreateTenant(ctx, slug, "Leak")
		if err != nil {
			t.Fatalf("tenant: %v", err)
		}
		uid, err := admin.CreateUser(ctx, slug, "local", "Leak User")
		if err != nil {
			t.Fatalf("user: %v", err)
		}
		ts = append(ts, tenant{
			id: tid, user: uid, session: uuid.Must(uuid.NewV7()).String(),
			marker: fmt.Sprintf("leakmarker%d", i),
			scope:  domain.Scope{TenantID: tid, UserID: uid, AgentID: "claude-code", SessionID: ""},
		})
	}

	owner, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("owner: %v", err)
	}
	for _, tn := range ts {
		if _, err := owner.Exec(ctx, `INSERT INTO onemem.agents (tenant_id, agent_key, name, adapter) VALUES ($1,$$claude-code$$,$$Claude Code$$,$$claude-code$$) ON CONFLICT DO NOTHING`, tn.id); err != nil {
			t.Fatalf("agent: %v", err)
		}
	}
	owner.Close(ctx)

	st, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()

	for _, tn := range ts {
		scope := tn.scope
		scope.SessionID = tn.session
		evs := []event.Event{startEvent(tn.id, tn.user, tn.session)}
		for i := 0; i < 90; i++ {
			evs = append(evs, noteEvent(tn.id, tn.user, tn.session, fmt.Sprintf("%s fact number %d", tn.marker, i)))
		}
		if _, err := st.AppendEvents(ctx, scope, evs, false); err != nil {
			t.Fatalf("seed tenant: %v", err)
		}
	}

	for i := 0; i < 10000; i++ {
		tn := ts[i%2]
		other := ts[(i+1)%2]
		query := tn.marker
		if i%3 == 0 {
			query = other.marker // must return zero rows for this tenant
		}
		facts, err := st.RecallFacts(ctx, tn.scope, domain.Query{Text: query, Limit: 5})
		if err != nil {
			t.Fatalf("query %d: %v", i, err)
		}
		for _, f := range facts {
			if !strings.Contains(f.Statement, tn.marker) {
				t.Fatalf("tenant leak at query %d: %q", i, f.Statement)
			}
		}
		if i%3 == 0 && len(facts) != 0 {
			t.Fatalf("foreign marker returned %d rows at query %d", len(facts), i)
		}
		// Without this a store that returns nothing would pass.
		if i%3 != 0 && len(facts) != 5 {
			t.Fatalf("own marker returned %d rows at query %d, want 5", len(facts), i)
		}
	}
}

func startEvent(tenant, user, session string) event.Event {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	src := "startup"
	return event.Event{
		SchemaVersion: 1,
		EventID:       uuid.Must(uuid.NewV7()).String(),
		TenantID:      tenant,
		UserID:        user,
		AgentID:       "claude-code",
		SessionID:     session,
		Ts:            now,
		Kind:          event.KindSessionStart,
		Session:       &event.Session{Source: event.SessionSource(src)},
		Provenance:    event.Provenance{Adapter: "test/leak", AdapterVersion: "0.0.1"},
	}
}

func noteEvent(tenant, user, session, content string) event.Event {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return event.Event{
		SchemaVersion: 1,
		EventID:       uuid.Must(uuid.NewV7()).String(),
		TenantID:      tenant,
		UserID:        user,
		AgentID:       "claude-code",
		SessionID:     session,
		Ts:            now,
		Kind:          event.KindNote,
		Content:       &content,
		Provenance:    event.Provenance{Adapter: "test/leak", AdapterVersion: "0.0.1"},
	}
}
