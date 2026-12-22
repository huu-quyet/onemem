package export

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/testkit/storetest"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

func seeded(t *testing.T) (*postgres.Store, domain.Scope) {
	t.Helper()
	ctx := context.Background()
	path := testpg.DSN(t)
	st, err := postgres.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	scope := domain.Scope{TenantID: auth.SeedTenantID, UserID: auth.SeedUserID, AgentID: "claude-code"}
	if _, err := st.AppendEvents(ctx, scope, storetest.Fixtures(t), false); err != nil {
		t.Fatal(err)
	}
	return st, scope
}

func TestExportMarkdownAndJSON(t *testing.T) {
	st, scope := seeded(t)
	ctx := context.Background()

	mdDir := t.TempDir()
	n, err := Run(ctx, st, scope, Options{Format: "markdown", OutDir: mdDir})
	if err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("no markdown files written")
	}
	entries, _ := os.ReadDir(mdDir)
	if len(entries) != n {
		t.Fatalf("files = %d, count = %d", len(entries), n)
	}
	body, _ := os.ReadFile(filepath.Join(mdDir, entries[0].Name()))
	if !strings.Contains(string(body), "confidence:") {
		t.Fatalf("missing frontmatter: %s", body)
	}

	jsonDir := t.TempDir()
	if _, err := Run(ctx, st, scope, Options{Format: "json", OutDir: jsonDir}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"events.jsonl", "facts.json"} {
		if _, err := os.Stat(filepath.Join(jsonDir, name)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	evb, _ := os.ReadFile(filepath.Join(jsonDir, "events.jsonl"))
	if got := strings.Count(string(evb), "\n"); got != 9 {
		t.Fatalf("events.jsonl lines = %d, want 9", got)
	}

	if _, err := Run(ctx, st, scope, Options{Format: "yaml", OutDir: jsonDir}); err == nil {
		t.Fatal("unsupported format accepted")
	}
}
