// Package config resolves the process configuration plane: flag > env > default.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // ONEMEM_TIMEZONE must work on a host without a zone database

	"github.com/huu-quyet/onemem/internal/platform/crypto"
)

// Mode is the process-wide auth mode.
type Mode string

const (
	ModeEmbedded   Mode = "embedded"
	ModeFederated  Mode = "federated"
	ModeHubManaged Mode = "hub_managed"
)

// Config is the resolved process configuration. It never carries policy; the
// policy plane is loaded separately (onemem.json or tenant_policies).
type Config struct {
	AuthMode        Mode
	ListenAddr      string
	DBURL           string
	DataDir         string
	PolicyFile      string
	TenantSlug      string
	UserExternalRef string

	JWTIssuer   string
	JWTAudience string
	JWKSURL     string
	// JWTGroupsClaim names the claim that lists the user's groups. Empty reads none.
	JWTGroupsClaim string
	JITEnabled     bool
	// JITTenantRegex is the allowlist pattern for a tenant external id that may
	// be provisioned on first login. Empty allows every well-formed claim.
	JITTenantRegex   string
	JITTenantPattern *regexp.Regexp

	// SCIM provisioning is federated-only. The token is bound to one tenant and
	// one issuer and only unlocks the Users endpoints.
	ScimToken  string
	ScimTenant string
	ScimIssuer string

	// EncryptionEnabled turns on AES-GCM envelope encryption of non-indexed
	// blobs. Indexed content and FTS stay plaintext. Off by default.
	EncryptionEnabled bool
	EncryptionKey     string

	// EmbeddedToken makes embedded mode serve the users of one application: a
	// request needs the token and may name its user.
	EmbeddedToken string
	// InstanceID is a secret of this run of the server. It answers the challenge of the
	// program that started it, which tells the server from another one on its port.
	InstanceID string
	// UI serves the web interface under /ui/, in a build that has it.
	UI bool

	CacheDriver string
	CacheDir    string

	MaxBodyBytes   int64
	ExtractEnabled bool
	// Timezone is where a day begins: for the dates shown beside memories, for
	// "tomorrow" in a turn and for "last week" in a query. Nil means UTC.
	Timezone *time.Location

	Vectors VectorBackend

	RateLimitEnabled   bool
	RateLimitIPRPS     float64
	RateLimitIPBurst   int
	RateLimitUserRPS   float64
	RateLimitUserBurst int

	// MetricsAddr is the separate listener for /metrics; empty keeps metrics off.
	// OTLPEndpoint is an OTLP/HTTP traces endpoint; empty keeps tracing off.
	MetricsAddr string
	// TrustedProxies lists proxy CIDRs whose X-Forwarded-For is believed;
	// empty trusts none.
	TrustedProxies string
	OTLPEndpoint   string

	ShutdownTimeout time.Duration
	// RecallTraceRetention is how long recall traces are kept; zero keeps none.
	RecallTraceRetention time.Duration
	AllowInsecure        bool
	Version              string
}

const minEmbeddedToken = 32

// Overrides carries flag values; empty fields fall back to env.
type Overrides struct {
	ListenAddr string
	DBURL      string
	PolicyFile string
}

// Load resolves configuration from env and flag overrides.
func Load(ov Overrides) (Config, error) {
	var p envParser
	c := Config{
		AuthMode:          Mode(os.Getenv("ONEMEM_AUTH_MODE")),
		ListenAddr:        env("ONEMEM_LISTEN_ADDR", "127.0.0.1:8080"),
		DBURL:             os.Getenv("ONEMEM_DB_URL"),
		DataDir:           env("ONEMEM_DATA_DIR", defaultDataDir()),
		TenantSlug:        env("ONEMEM_TENANT_SLUG", "local"),
		UserExternalRef:   env("ONEMEM_USER_EXTERNAL_REF", "local"),
		JWTIssuer:         os.Getenv("ONEMEM_JWT_ISSUER"),
		JWTAudience:       env("ONEMEM_JWT_AUDIENCE", "onemem"),
		JWKSURL:           os.Getenv("ONEMEM_JWKS_URL"),
		JWTGroupsClaim:    os.Getenv("ONEMEM_JWT_GROUPS_CLAIM"),
		JITTenantRegex:    os.Getenv("ONEMEM_JIT_TENANT_REGEX"),
		ScimToken:         os.Getenv("ONEMEM_SCIM_TOKEN"),
		ScimTenant:        os.Getenv("ONEMEM_SCIM_TENANT"),
		ScimIssuer:        os.Getenv("ONEMEM_SCIM_ISSUER"),
		EncryptionEnabled: p.boolEnv("ONEMEM_ENCRYPTION_ENABLED", false),
		EncryptionKey:     os.Getenv("ONEMEM_ENCRYPTION_KEY"),
		JITEnabled:        p.boolEnv("ONEMEM_JIT_PROVISIONING", true),
		CacheDriver:       env("ONEMEM_CACHE_DRIVER", "auto"),
		CacheDir:          env("ONEMEM_CACHE_DIR", ""),
		MaxBodyBytes:      p.int64Env("ONEMEM_MAX_BODY_BYTES", 8<<20),
		ExtractEnabled:    p.boolEnv("ONEMEM_EXTRACT_ENABLED", true),
		MetricsAddr:       os.Getenv("ONEMEM_METRICS_ADDR"),
		TrustedProxies:    os.Getenv("ONEMEM_TRUSTED_PROXIES"),
		OTLPEndpoint:      os.Getenv("ONEMEM_OTLP_ENDPOINT"),
		ShutdownTimeout:   15 * time.Second,

		RecallTraceRetention: 30 * 24 * time.Hour,

		UI:                 p.boolEnv("ONEMEM_UI", true),
		RateLimitEnabled:   p.boolEnv("ONEMEM_RATE_LIMIT_ENABLED", true),
		RateLimitIPRPS:     p.floatEnv("ONEMEM_RATE_LIMIT_IP_RPS", 50),
		RateLimitIPBurst:   p.intEnv("ONEMEM_RATE_LIMIT_IP_BURST", 100),
		RateLimitUserRPS:   p.floatEnv("ONEMEM_RATE_LIMIT_USER_RPS", 20),
		RateLimitUserBurst: p.intEnv("ONEMEM_RATE_LIMIT_USER_BURST", 40),
	}

	if err := errors.Join(p.errs...); err != nil {
		return Config{}, err
	}

	// Earlier drafts documented these. Starting anyway would let an operator
	// believe the hub redacts text or shares a cache.
	if v := os.Getenv("ONEMEM_PII_REDACTION"); v != "" && v != "off" {
		return Config{}, fmt.Errorf("ONEMEM_PII_REDACTION is not supported: redact in the client, before text is sent")
	}
	if os.Getenv("ONEMEM_REDIS_URL") != "" {
		return Config{}, fmt.Errorf("ONEMEM_REDIS_URL is not supported: there is no Redis cache driver")
	}

	loc, err := Timezone()
	if err != nil {
		return Config{}, err
	}
	if c.Vectors, err = LoadVectorBackend(); err != nil {
		return Config{}, err
	}
	c.Timezone = loc
	if d := os.Getenv("ONEMEM_SHUTDOWN_TIMEOUT"); d != "" {
		parsed, err := time.ParseDuration(d)
		if err != nil {
			return Config{}, fmt.Errorf("ONEMEM_SHUTDOWN_TIMEOUT: %w", err)
		}
		c.ShutdownTimeout = parsed
	}
	if d := os.Getenv("ONEMEM_RECALL_TRACE_RETENTION"); d != "" {
		parsed, err := time.ParseDuration(d)
		if err != nil || parsed < 0 {
			return Config{}, fmt.Errorf("ONEMEM_RECALL_TRACE_RETENTION: %q is not a duration such as 720h, or 0", d)
		}
		c.RecallTraceRetention = parsed
	}
	if c.AllowInsecure = os.Getenv("ONEMEM_ALLOW_INSECURE_EMBEDDED") == "1"; c.AllowInsecure {
		c.AllowInsecure = true
	}

	if ov.ListenAddr != "" {
		c.ListenAddr = ov.ListenAddr
	}
	if ov.DBURL != "" {
		c.DBURL = ov.DBURL
	}
	c.EmbeddedToken = os.Getenv("ONEMEM_EMBEDDED_TOKEN")
	c.InstanceID = os.Getenv("ONEMEM_INSTANCE_ID")
	c.PolicyFile = firstNonEmpty(ov.PolicyFile, os.Getenv("ONEMEM_POLICY_FILE"))

	if c.CacheDir == "" {
		c.CacheDir = defaultCacheDir()
	}

	if err := c.validate(); err != nil {
		return Config{}, err
	}
	return c, nil
}

// Timezone reads ONEMEM_TIMEZONE; unset means the zone of the host.
func Timezone() (*time.Location, error) {
	name := os.Getenv("ONEMEM_TIMEZONE")
	if name == "" {
		return time.Local, nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("ONEMEM_TIMEZONE: %q is not a time zone name such as Asia/Ho_Chi_Minh or UTC", name)
	}
	return loc, nil
}

// validate enforces fail-closed startup rules.
func (c *Config) validate() error {
	switch c.AuthMode {
	case ModeEmbedded, ModeFederated, ModeHubManaged:
	case "":
		return fmt.Errorf("ONEMEM_AUTH_MODE is required (embedded|federated|hub_managed)")
	default:
		return fmt.Errorf("ONEMEM_AUTH_MODE %q is not supported", c.AuthMode)
	}

	if c.DBURL == "" {
		return fmt.Errorf("ONEMEM_DB_URL is required: PostgreSQL is the only storage backend")
	}
	host, _, err := net.SplitHostPort(c.ListenAddr)
	if err != nil {
		return fmt.Errorf("ONEMEM_LISTEN_ADDR %q: %w", c.ListenAddr, err)
	}
	if c.AuthMode == ModeEmbedded && !isLoopback(host) && !c.AllowInsecure {
		return fmt.Errorf("embedded mode must bind to loopback, got %q (set ONEMEM_ALLOW_INSECURE_EMBEDDED=1 only for tests)", c.ListenAddr)
	}
	if c.EmbeddedToken != "" {
		if c.AuthMode != ModeEmbedded {
			return fmt.Errorf("ONEMEM_EMBEDDED_TOKEN is only for embedded mode")
		}
		if len(c.EmbeddedToken) < minEmbeddedToken {
			return fmt.Errorf("ONEMEM_EMBEDDED_TOKEN must have at least %d characters", minEmbeddedToken)
		}
	}
	if c.AuthMode == ModeFederated && (c.JWTIssuer == "" || c.JWKSURL == "") {
		return fmt.Errorf("federated mode requires ONEMEM_JWT_ISSUER and ONEMEM_JWKS_URL")
	}
	if c.JITTenantRegex != "" {
		// The pattern must match the whole claim: an unanchored allowlist would
		// also admit a tenant that merely contains an allowed name.
		pattern, err := regexp.Compile(`^(?:` + c.JITTenantRegex + `)$`)
		if err != nil {
			return fmt.Errorf("ONEMEM_JIT_TENANT_REGEX %q: %w", c.JITTenantRegex, err)
		}
		c.JITTenantPattern = pattern
	}
	if c.ScimToken != "" {
		if c.AuthMode != ModeFederated {
			return fmt.Errorf("ONEMEM_SCIM_TOKEN is only supported in federated mode")
		}
		if c.ScimTenant == "" || c.ScimIssuer == "" {
			return fmt.Errorf("ONEMEM_SCIM_TENANT and ONEMEM_SCIM_ISSUER are required with ONEMEM_SCIM_TOKEN")
		}
	}
	if c.EncryptionEnabled {
		key, err := crypto.ParseKey(c.EncryptionKey)
		if err != nil {
			return fmt.Errorf("ONEMEM_ENCRYPTION_KEY: %w", err)
		}
		if len(key) != 32 {
			return fmt.Errorf("ONEMEM_ENCRYPTION_KEY must decode to 32 bytes, got %d", len(key))
		}
	}
	if c.MaxBodyBytes < 1024 {
		return fmt.Errorf("ONEMEM_MAX_BODY_BYTES must be at least 1024")
	}
	if c.ShutdownTimeout <= 0 {
		return fmt.Errorf("ONEMEM_SHUTDOWN_TIMEOUT must be positive")
	}
	switch c.CacheDriver {
	case "auto", "bbolt", "lru", "none":
	case "redis":
		return fmt.Errorf("redis cache driver is not supported (use bbolt, lru or none)")
	default:
		return fmt.Errorf("ONEMEM_CACHE_DRIVER %q is not supported", c.CacheDriver)
	}
	if c.MetricsAddr != "" {
		if _, _, err := net.SplitHostPort(c.MetricsAddr); err != nil {
			return fmt.Errorf("ONEMEM_METRICS_ADDR must be host:port: %w", err)
		}
	}
	if c.OTLPEndpoint != "" {
		if u, err := url.Parse(c.OTLPEndpoint); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("ONEMEM_OTLP_ENDPOINT must be an http(s) URL")
		}
	}
	if c.RateLimitEnabled {
		if c.RateLimitIPRPS <= 0 || c.RateLimitIPBurst < 1 {
			return fmt.Errorf("ONEMEM_RATE_LIMIT_IP_RPS must be positive and ONEMEM_RATE_LIMIT_IP_BURST at least 1")
		}
		if c.RateLimitUserRPS <= 0 || c.RateLimitUserBurst < 1 {
			return fmt.Errorf("ONEMEM_RATE_LIMIT_USER_RPS must be positive and ONEMEM_RATE_LIMIT_USER_BURST at least 1")
		}
	}
	return nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// envParser collects malformed values: falling back to the default would leave
// a typo such as ONEMEM_RATE_LIMIT_ENABLED=ture unnoticed.
type envParser struct{ errs []error }

func parseEnv[T any](p *envParser, key string, def T, parse func(string) (T, error)) T {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	out, err := parse(v)
	if err != nil {
		p.errs = append(p.errs, fmt.Errorf("%s=%q: %w", key, v, err))
		return def
	}
	return out
}

func (p *envParser) boolEnv(key string, def bool) bool {
	return parseEnv(p, key, def, strconv.ParseBool)
}

func (p *envParser) int64Env(key string, def int64) int64 {
	return parseEnv(p, key, def, func(v string) (int64, error) { return strconv.ParseInt(v, 10, 64) })
}

func (p *envParser) intEnv(key string, def int) int {
	return parseEnv(p, key, def, strconv.Atoi)
}

func (p *envParser) floatEnv(key string, def float64) float64 {
	return parseEnv(p, key, def, func(v string) (float64, error) { return strconv.ParseFloat(v, 64) })
}

func defaultDataDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ".onemem"
	}
	return strings.TrimRight(home, `/\`) + string(os.PathSeparator) + ".onemem"
}

func defaultCacheDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ".cache/onemem"
	}
	return strings.TrimRight(home, `/\`) + string(os.PathSeparator) + ".cache" + string(os.PathSeparator) + "onemem"
}
