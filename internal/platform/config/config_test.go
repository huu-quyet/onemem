package config

import (
	"strings"
	"testing"
	"time"
)

func setBaseEnv(t *testing.T) {
	t.Helper()
	for k, v := range map[string]string{
		"ONEMEM_AUTH_MODE":               "embedded",
		"ONEMEM_LISTEN_ADDR":             "127.0.0.1:8080",
		"ONEMEM_DB_URL":                  "postgres://127.0.0.1/onemem",
		"ONEMEM_DATA_DIR":                "",
		"ONEMEM_POLICY_FILE":             "",
		"ONEMEM_CACHE_DRIVER":            "auto",
		"ONEMEM_CACHE_DIR":               "",
		"ONEMEM_EMBEDDING_PROVIDER":      "none",
		"ONEMEM_LOG_LEVEL":               "info",
		"ONEMEM_ALLOW_INSECURE_EMBEDDED": "",
	} {
		t.Setenv(k, v)
	}
}

func TestTimezone(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("ONEMEM_TIMEZONE", "Asia/Ho_Chi_Minh")
	cfg, err := Load(Overrides{})
	if err != nil {
		t.Fatal(err)
	}
	if day := time.Date(2024, 3, 1, 23, 0, 0, 0, time.UTC).In(cfg.Timezone).Day(); day != 2 {
		t.Fatalf("day = %d in %v, want the 2nd", day, cfg.Timezone)
	}
	t.Setenv("ONEMEM_TIMEZONE", "Hanoi")
	if _, err := Load(Overrides{}); err == nil || !strings.Contains(err.Error(), "ONEMEM_TIMEZONE") {
		t.Fatalf("err = %v, want the bad zone name reported", err)
	}
	t.Setenv("ONEMEM_TIMEZONE", "")
	if cfg, err = Load(Overrides{}); err != nil || cfg.Timezone != time.Local {
		t.Fatalf("default = %v, %v; want the zone of the host", cfg.Timezone, err)
	}
}

func TestLoadDefaults(t *testing.T) {
	setBaseEnv(t)
	cfg, err := Load(Overrides{})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AuthMode != ModeEmbedded {
		t.Fatalf("mode = %q", cfg.AuthMode)
	}
	if cfg.ListenAddr != "127.0.0.1:8080" {
		t.Fatalf("listen = %q", cfg.ListenAddr)
	}
	if cfg.DBURL != "postgres://127.0.0.1/onemem" {
		t.Fatalf("db url = %q", cfg.DBURL)
	}
}

func TestLoadRequiresDatabase(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("ONEMEM_DB_URL", "")
	if _, err := Load(Overrides{}); err == nil || !strings.Contains(err.Error(), "ONEMEM_DB_URL") {
		t.Fatalf("err = %v, want ONEMEM_DB_URL to be required in every mode", err)
	}
}

func TestEmbeddedRejectsPublicBind(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("ONEMEM_LISTEN_ADDR", "0.0.0.0:8080")
	if _, err := Load(Overrides{}); err == nil {
		t.Fatal("expected embedded public bind to fail")
	}
}

func TestRedisDriverRejected(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("ONEMEM_CACHE_DRIVER", "redis")
	if _, err := Load(Overrides{}); err == nil || !strings.Contains(err.Error(), "redis") {
		t.Fatalf("expected redis rejection, got %v", err)
	}
}

func TestFlagOverridesEnv(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("ONEMEM_LISTEN_ADDR", "127.0.0.1:8081")
	cfg, err := Load(Overrides{ListenAddr: "127.0.0.1:9999"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ListenAddr != "127.0.0.1:9999" {
		t.Fatalf("listen = %q, want flag value", cfg.ListenAddr)
	}
}

func TestGroupsClaimIsOffByDefault(t *testing.T) {
	setBaseEnv(t)
	for _, claim := range []string{"", "groups"} {
		t.Setenv("ONEMEM_JWT_GROUPS_CLAIM", claim)
		if cfg, err := Load(Overrides{}); err != nil || cfg.JWTGroupsClaim != claim {
			t.Errorf("claim = %q, %v; want %q", cfg.JWTGroupsClaim, err, claim)
		}
	}
}

// The allowlist gates which tenants may be provisioned on first login, so the
// compiled pattern has to survive Load; losing it allows every tenant.
func TestLoadKeepsJITTenantPattern(t *testing.T) {
	t.Setenv("ONEMEM_AUTH_MODE", "hub_managed")
	t.Setenv("ONEMEM_DB_URL", "postgres://localhost/none")
	t.Setenv("ONEMEM_JIT_TENANT_REGEX", "acme-[0-9]+|corp")
	cfg, err := Load(Overrides{})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.JITTenantPattern == nil {
		t.Fatal("ONEMEM_JIT_TENANT_REGEX was compiled and then dropped: every tenant would be allowed")
	}
	for claim, want := range map[string]bool{
		"acme-1": true, "corp": true, "evil": false, "evil-acme-1": false, "acme-1-evil": false, "corporate": false,
	} {
		if got := cfg.JITTenantPattern.MatchString(claim); got != want {
			t.Errorf("tenant claim %q allowed = %v, want %v", claim, got, want)
		}
	}
}

func TestEmbeddedTokenIsLongAndOnlyForEmbeddedMode(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("ONEMEM_EMBEDDED_TOKEN", "short")
	if _, err := Load(Overrides{}); err == nil || !strings.Contains(err.Error(), "ONEMEM_EMBEDDED_TOKEN") {
		t.Fatalf("short token: %v", err)
	}
	token := strings.Repeat("x", 32)
	t.Setenv("ONEMEM_EMBEDDED_TOKEN", token)
	if cfg, err := Load(Overrides{}); err != nil || cfg.EmbeddedToken != token {
		t.Fatalf("token = %q, %v", cfg.EmbeddedToken, err)
	}
	t.Setenv("ONEMEM_AUTH_MODE", "hub_managed")
	if _, err := Load(Overrides{}); err == nil {
		t.Fatal("the token was accepted outside embedded mode")
	}
}
