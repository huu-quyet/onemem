package postgres

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/domain/audit"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

func TestAuditChainAppendsPerTenant(t *testing.T) {
	ctx := context.Background()
	dsn := testpg.DSN(t)
	admin, err := OpenAdmin(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)

	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
	tenantID, err := admin.CreateTenant(ctx, "audit-"+suffix, "Audit")
	if err != nil {
		t.Fatal(err)
	}
	otherID, err := admin.CreateTenant(ctx, "audit-other-"+suffix, "Other")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if err := admin.AppendAudit(ctx, tenantID, "system", "cli", "token.rotate", "api_token", "p",
			map[string]any{"i": i}); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	rows, err := admin.AuditChain(ctx, tenantID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3", len(rows))
	}
	if _, brk := audit.Verify(tenantID, rows); brk != nil {
		t.Fatalf("verify: %+v", brk)
	}

	// Each tenant has its own chain.
	other, err := admin.AuditChain(ctx, otherID)
	if err != nil {
		t.Fatal(err)
	}
	if len(other) != 0 {
		t.Fatalf("other tenant rows = %d, want 0", len(other))
	}

	// A modified row is detected at that row.
	if _, err := admin.conn.Exec(ctx,
		`UPDATE onemem.audit_log SET actor_id = 'mallory' WHERE tenant_id = $1 AND chain_seq = 2`, tenantID); err != nil {
		t.Fatalf("tamper: %v", err)
	}
	rows, err = admin.AuditChain(ctx, tenantID)
	if err != nil {
		t.Fatal(err)
	}
	if _, brk := audit.Verify(tenantID, rows); brk == nil || brk.Seq != 2 {
		t.Fatalf("break = %+v, want seq 2", brk)
	}
}

func TestAuditChainConcurrentAppendsStayLinked(t *testing.T) {
	ctx := context.Background()
	dsn := testpg.DSN(t)
	admin, err := OpenAdmin(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
	tenantID, err := admin.CreateTenant(ctx, "audit-par-"+suffix, "Parallel")
	if err != nil {
		t.Fatal(err)
	}

	const workers, each = 4, 5
	var wg sync.WaitGroup
	errs := make(chan error, workers*each)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a, err := OpenAdmin(ctx, dsn)
			if err != nil {
				errs <- err
				return
			}
			defer a.Close(ctx)
			for i := 0; i < each; i++ {
				if err := a.AppendAudit(ctx, tenantID, "system", "cli", "memory.write", "event", "e", nil); err != nil {
					errs <- err
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("append: %v", err)
	}

	rows, err := admin.AuditChain(ctx, tenantID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != workers*each {
		t.Fatalf("rows = %d, want %d", len(rows), workers*each)
	}
	if _, brk := audit.Verify(tenantID, rows); brk != nil {
		t.Fatalf("verify: %+v", brk)
	}
}
