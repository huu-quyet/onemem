package postgres

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

func TestTenantPolicyApplyShowAndIsolation(t *testing.T) {
	ctx := context.Background()
	dsn := testpg.DSN(t)
	st, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	admin, err := OpenAdmin(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)

	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
	slugA, slugB := "pol-a-"+suffix, "pol-b-"+suffix
	idA, err := admin.CreateTenant(ctx, slugA, "A")
	if err != nil {
		t.Fatal(err)
	}
	idB, err := admin.CreateTenant(ctx, slugB, "B")
	if err != nil {
		t.Fatal(err)
	}

	// No row yet: the server falls back; show reports not found.
	if _, found, err := st.TenantPolicy(ctx, idA); err != nil || found {
		t.Fatalf("before apply: found=%v err=%v", found, err)
	}
	if _, found, err := admin.ShowTenantPolicy(ctx, slugA); err != nil || found {
		t.Fatalf("show before apply: found=%v err=%v", found, err)
	}

	p := policy.Default()
	p.Context.RecallBudgetTokens = 2048
	raw, version := canonical(t, p)

	changed, err := admin.ApplyTenantPolicy(ctx, slugA, raw, version, "cli")
	if err != nil || !changed {
		t.Fatalf("first apply: changed=%v err=%v", changed, err)
	}
	// Same hash: no-op, and no second audit row.
	changed, err = admin.ApplyTenantPolicy(ctx, slugA, raw, version, "cli")
	if err != nil || changed {
		t.Fatalf("repeat apply: changed=%v err=%v, want unchanged", changed, err)
	}
	var audits int
	if err := admin.conn.QueryRow(ctx,
		`SELECT count(*) FROM onemem.audit_log WHERE tenant_id = $1 AND action = 'policy.apply'`, idA).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 1 {
		t.Fatalf("audit rows = %d, want 1", audits)
	}

	// The app role reads it back, and parses to the version that was applied.
	got, found, err := st.TenantPolicy(ctx, idA)
	if err != nil || !found {
		t.Fatalf("read back: found=%v err=%v", found, err)
	}
	parsed, gotVersion, err := policy.Parse(got)
	if err != nil || gotVersion != version || parsed.Context.RecallBudgetTokens != 2048 {
		t.Fatalf("stored policy: version %q err %v ctx %+v", gotVersion, err, parsed.Context)
	}

	// A different tenant must not see A's policy.
	if _, found, err := st.TenantPolicy(ctx, idB); err != nil || found {
		t.Fatalf("tenant B sees a policy: found=%v err=%v", found, err)
	}

	// Changing the policy changes the stored version.
	p.Context.RecallBudgetTokens = 3000
	raw2, version2 := canonical(t, p)
	if changed, err := admin.ApplyTenantPolicy(ctx, slugA, raw2, version2, "cli"); err != nil || !changed {
		t.Fatalf("second apply: changed=%v err=%v", changed, err)
	}
	row, found, err := admin.ShowTenantPolicy(ctx, slugA)
	if err != nil || !found || row.Version != version2 {
		t.Fatalf("show after change: %+v found=%v err=%v", row, found, err)
	}

	if _, err := admin.ApplyTenantPolicy(ctx, "missing-"+suffix, raw, version, "cli"); err == nil {
		t.Fatal("apply for an unknown tenant must fail")
	}
}

func canonical(t *testing.T, p policy.Policy) ([]byte, string) {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	_, version, err := policy.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return raw, version
}
