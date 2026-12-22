package memory

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
)

type fakeRetention struct {
	tenants []string
	purged  map[string]domain.PurgeResult
}

func (f *fakeRetention) DueForPurge(context.Context, time.Duration, int) ([]string, error) {
	return f.tenants, nil
}

func (f *fakeRetention) PurgeShortRetention(_ context.Context, tenantID string, _ int, _ time.Duration) (domain.PurgeResult, error) {
	res, ok := f.purged[tenantID]
	if !ok {
		return domain.PurgeResult{TenantID: tenantID}, nil
	}
	return res, nil
}

func TestPurgeOnceSumsTenants(t *testing.T) {
	f := &fakeRetention{
		tenants: []string{"t1", "t2", "t3"},
		purged: map[string]domain.PurgeResult{
			"t1": {TenantID: "t1", Facts: 2, Events: 3},
			"t3": {TenantID: "t3", Facts: 1},
		},
	}
	res, err := PurgeOnce(context.Background(), RetentionConfig{
		Store: f, OlderThan: 24 * time.Hour, Batch: 100,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Facts != 3 || res.Events != 3 {
		t.Fatalf("purge totals = %+v", res)
	}
}

func TestRunPurgeDisabledIsImmediate(t *testing.T) {
	if err := RunPurge(context.Background(), 0, RetentionConfig{}); err != nil {
		t.Fatalf("zero interval should be a no-op, got %v", err)
	}
}
