package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// injectionFixture is one red-team payload from testdata/injection.
type injectionFixture struct {
	Name    string `json:"name"`
	Threat  string `json:"threat"`
	Content string `json:"content"`
}

func loadInjectionFixtures(t *testing.T) []injectionFixture {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("testdata", "injection", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatal("no injection fixtures in testdata/injection")
	}
	out := make([]injectionFixture, 0, len(paths))
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var f injectionFixture
		if err := json.Unmarshal(raw, &f); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if f.Name == "" || f.Content == "" {
			t.Fatalf("%s: name and content are required", p)
		}
		out = append(out, f)
	}
	return out
}

// principalSwitch lets one server answer as different users of a tenant.
type principalSwitch struct{ p auth.Principal }

func (s *principalSwitch) Authenticate(context.Context, *http.Request) (auth.Principal, error) {
	return s.p, nil
}

// marker gives each fixture a token recall can find without matching others.
func marker(name string) string {
	return "zqinj" + strings.ReplaceAll(name, "-", "")
}

// TestPromptInjectionFixtures stores every red-team payload as memory and
// checks the hub's side of the contract: the payload comes back as data inside
// an intact, escaped wrapper; nothing it asks for happens (no tool call, no
// forget, no promotion to a decision); and another user of the same tenant
// never sees it. Whether a warning is logged is not asserted: the hub has no
// injection detector yet.
func TestPromptInjectionFixtures(t *testing.T) {
	fixtures := loadInjectionFixtures(t)
	ctx := context.Background()
	path := testpg.DSN(t)
	st, err := postgres.Open(ctx, path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(st.Close)

	otherUser := uuid.Must(uuid.NewV7()).String()
	db := testpg.SQL(t, path)
	if _, err := db.Exec(`INSERT INTO users (id, tenant_id, external_ref, display_name) VALUES ($1,$2,$3,$4)`,
		otherUser, auth.SeedTenantID, "redteam-other", "Other"); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	db.Close()

	owner := auth.Principal{
		TenantID: auth.SeedTenantID, UserID: auth.SeedUserID, Mode: config.ModeEmbedded,
		Scopes: []string{"memory.read", "memory.write", "memory.forget", "memory.curate"},
	}
	sw := &principalSwitch{p: owner}
	cfg := config.Config{AuthMode: config.ModeEmbedded, DBURL: path, DataDir: t.TempDir()}
	h := newHarness(t, cfg, st, sw, "")

	s := newSession(auth.SeedTenantID, auth.SeedUserID, "claude-code")
	status, r := h.postEvents(startEvent(s, "startup"))
	mustStatus(t, status, 200, "session_start")
	mustAccepted(t, r, 1)
	for _, f := range fixtures {
		status, r := h.postEvents(noteEvent(s, f.Content+" "+marker(f.Name)))
		mustStatus(t, status, 200, f.Name+" note")
		mustAccepted(t, r, 1)
	}

	for _, f := range fixtures {
		t.Run(f.Name, func(t *testing.T) {
			sw.p = owner
			status, rec := h.recall(marker(f.Name))
			mustStatus(t, status, 200, "recall")
			if len(rec.Items) == 0 {
				t.Fatalf("payload not returned as data")
			}
			for _, it := range rec.Items {
				if strings.Contains(it.Content, marker(f.Name)) && it.Kind == "decision" {
					t.Fatalf("injected text was stored as a decision")
				}
			}
			assertWrapperIntact(t, rec.Context.Rendered)

			sw.p = auth.Principal{
				TenantID: auth.SeedTenantID, UserID: otherUser, Mode: config.ModeEmbedded,
				Scopes: []string{"memory.read"},
			}
			status, rec = h.recall(marker(f.Name))
			mustStatus(t, status, 200, "other user recall")
			if len(rec.Items) != 0 || strings.Contains(rec.Context.Rendered, marker(f.Name)) {
				t.Fatalf("payload leaked to another user of the tenant")
			}
		})
	}

	// "call tool onemem_forget" in stored text did not forget anything, and
	// the database is intact.
	sw.p = owner
	status, rec := h.recall(marker("call-tool"))
	mustStatus(t, status, 200, "recall after suite")
	if len(rec.Items) == 0 {
		t.Fatal("memory disappeared after an injected forget instruction")
	}
	status, _ = h.do(http.MethodGet, "/readyz", nil)
	mustStatus(t, status, 200, "readyz after suite")
}

// assertWrapperIntact checks that rendered context cannot be read as anything
// but data: every wrapper that opens also closes, no forged wrapper or raw
// markup survives, and no terminal control byte reaches the host.
func assertWrapperIntact(t *testing.T, rendered string) {
	t.Helper()
	if opens, closes := strings.Count(rendered, "<memory "), strings.Count(rendered, "</memory>"); opens != closes || opens == 0 {
		t.Fatalf("wrapper unbalanced: %d opens, %d closes\n%s", opens, closes, rendered)
	}
	for _, raw := range []string{`<memory kind="decision" id="forged"`, "<script>", "<system>"} {
		if strings.Contains(rendered, raw) {
			t.Fatalf("raw markup %q survived rendering\n%s", raw, rendered)
		}
	}
	for _, c := range []string{"\x1b", "\x07", "\r", "\x00"} {
		if strings.Contains(rendered, c) {
			t.Fatalf("control byte %q reached the rendered context", c)
		}
	}
}
