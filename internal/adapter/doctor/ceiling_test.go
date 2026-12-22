package doctor

import (
	"context"
	"strings"
	"testing"

	"github.com/huu-quyet/onemem/internal/adapter/stats"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

func TestEvaluateCeilingsWarns(t *testing.T) {
	ceiling := profileCeiling{Profile: "test", Events: 10, Facts: 5, Size: 100}
	if c := evaluateCeilings(ceiling, stats.Stats{Events: 10, Facts: 5, DBSizeBytes: 100}); c.Status != StatusOK {
		t.Fatalf("at the ceiling: %+v, want ok", c)
	}
	c := evaluateCeilings(ceiling, stats.Stats{Events: 11, Facts: 6, DBSizeBytes: 200})
	if c.Status != StatusWarn {
		t.Fatalf("over the ceiling: %+v, want warn", c)
	}
	if !strings.Contains(c.Detail, "over events, facts, size ceiling") {
		t.Fatalf("detail %q does not name the breached counters", c.Detail)
	}
	if !strings.Contains(c.Detail, "11/10 events") {
		t.Fatalf("detail %q does not carry the measured count", c.Detail)
	}
}

func TestProfileCeilingCheckSkipsWithoutDatabase(t *testing.T) {
	if _, ok := profileCeilingCheck(context.Background(), config.Config{AuthMode: config.ModeEmbedded}); ok {
		t.Fatal("embedded config without a DSN must not be checked")
	}
	if _, ok := profileCeilingCheck(context.Background(), config.Config{AuthMode: config.ModeHubManaged}); ok {
		t.Fatal("hub-managed config without a DSN must not be checked")
	}
}

func TestStorageCheckReportsProfileCounts(t *testing.T) {
	path := testpg.DSN(t)
	cfg := config.Config{
		AuthMode:   config.ModeEmbedded,
		DBURL:      path,
		TenantSlug: "local",
		DataDir:    t.TempDir(),
	}
	c := storageCheck(cfg)
	if c.Status != StatusOK {
		t.Fatalf("storage: %+v, want ok", c)
	}
	if !strings.Contains(c.Detail, "dev") || !strings.Contains(c.Detail, "events") {
		t.Fatalf("detail %q does not report the profile counters", c.Detail)
	}
}
