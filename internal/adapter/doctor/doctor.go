// Package doctor runs preflight and health checks against one deployment.
// It never prints memory content, tokens or PII.
package doctor

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/adapter/postgres/migrate"
	"github.com/huu-quyet/onemem/internal/platform/config"
)

// Status is one check outcome.
type Status string

const (
	StatusOK   Status = "ok"
	StatusWarn Status = "warn"
	StatusFail Status = "fail"
)

// Check is a single named result.
type Check struct {
	Name   string `json:"name"`
	Status Status `json:"status"`
	Detail string `json:"detail,omitempty"`
}

// Report is the full doctor output.
type Report struct {
	Status Status  `json:"status"`
	Checks []Check `json:"checks"`
}

// ExitCode maps the report to 0 ok, 1 warning, 2 failure.
func (r Report) ExitCode() int {
	code := 0
	for _, c := range r.Checks {
		switch c.Status {
		case StatusFail:
			return 2
		case StatusWarn:
			code = 1
		}
	}
	return code
}

// Run executes every applicable check for cfg.
func Run(ctx context.Context, cfg config.Config) Report {
	return RunWithOptions(ctx, cfg, Options{})
}

// RunWithOptions is Run with inputs outside the process configuration, such
// as the read-only probe connection.
func RunWithOptions(ctx context.Context, cfg config.Config, opts Options) Report {
	var checks []Check
	add := func(name string, st Status, detail string) {
		checks = append(checks, Check{Name: name, Status: st, Detail: detail})
	}

	checks = append(checks, checkPostgres(ctx, cfg, opts)...)
	checks = append(checks, checkCache(cfg)...)

	// Disk headroom on the data dir.
	diskDir := cfg.DataDir
	if _, err := os.Stat(diskDir); err != nil {
		diskDir = "."
	}
	c := diskCheck(diskDir)
	add(c.Name, c.Status, c.Detail)
	for _, c := range []Check{policyFileCheck(cfg), storageCheck(cfg)} {
		add(c.Name, c.Status, c.Detail)
	}

	report := Report{Status: StatusOK, Checks: checks}
	for _, c := range checks {
		switch c.Status {
		case StatusFail:
			report.Status = StatusFail
		case StatusWarn:
			if report.Status != StatusFail {
				report.Status = StatusWarn
			}
		}
	}
	return report
}

// MarshalJSON is used by `onemem doctor --json`.
func (r Report) JSON() ([]byte, error) { return json.MarshalIndent(r, "", "  ") }

func checkPostgres(ctx context.Context, cfg config.Config, opts Options) []Check {
	var out []Check
	add := func(name string, st Status, detail string) {
		out = append(out, Check{Name: name, Status: st, Detail: detail})
	}
	if cfg.DBURL == "" {
		add("db", StatusFail, "ONEMEM_DB_URL is empty")
		return out
	}
	serving, err := pgx.Connect(ctx, cfg.DBURL)
	if err != nil {
		add("db", StatusFail, err.Error())
		return out
	}
	defer serving.Close(ctx)
	add("db", StatusOK, "postgres reachable")

	// ONEMEM_DB_URL is the credential serve runs with, so its session_user must
	// not be able to bypass row level security.
	servingRole, roleErr := readSessionRole(ctx, serving)
	if roleErr != nil {
		add("login-role", StatusFail, roleErr.Error())
	} else {
		c := servingRoleCheck(servingRole)
		if c.Status == StatusFail && cfg.AuthMode == config.ModeEmbedded {
			// One local tenant: an owner login weakens defence in depth but
			// there is no second tenant to leak to.
			c.Status = StatusWarn
		}
		add(c.Name, c.Status, c.Detail)
	}

	// Probes run on the read-only connection when one is configured, else on
	// the serving connection switched to onemem_readonly when it cannot read
	// on its own (a NOINHERIT login).
	conn, probeRole, probeErr := serving, servingRole, roleErr
	if opts.ReadonlyDBURL != "" {
		ro, err := pgx.Connect(ctx, opts.ReadonlyDBURL)
		if err != nil {
			add("readonly-role", StatusFail, "ONEMEM_READONLY_DB_URL: "+err.Error())
			return out
		}
		defer ro.Close(ctx)
		conn = ro
		probeRole, probeErr = readSessionRole(ctx, ro)
		if probeErr != nil {
			add("readonly-role", StatusFail, probeErr.Error())
		} else {
			c := readonlyRoleCheck(probeRole)
			add(c.Name, c.Status, c.Detail)
		}
	}
	if probeErr == nil {
		if err := assumeReadonly(ctx, conn, probeRole); err != nil {
			add("probe-role", StatusFail, err.Error())
		}
	}
	c := clockCheck(ctx, conn)
	add(c.Name, c.Status, c.Detail)

	rows, err := conn.Query(ctx, `SELECT version FROM onemem.schema_migrations ORDER BY version`)
	if err != nil {
		add("schema", StatusFail, "schema_migrations unreadable: "+err.Error())
	} else {
		var applied []migrate.AppliedMigration
		for rows.Next() {
			var v int
			if err := rows.Scan(&v); err == nil {
				applied = append(applied, migrate.AppliedMigration{Version: v})
			}
		}
		rows.Close()
		c := schemaVersionCheck(applied, migrate.Latest())
		add(c.Name, c.Status, c.Detail)
	}

	var missingRLS, forcedRLS int
	err = conn.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE NOT (c.relrowsecurity AND c.relforcerowsecurity)),
		       count(*) FILTER (WHERE c.relrowsecurity AND c.relforcerowsecurity)
		  FROM pg_class c
		  JOIN pg_namespace n ON n.oid = c.relnamespace
		 WHERE n.nspname = 'onemem' AND c.relkind = 'r'
		   AND c.relname NOT IN ('schema_migrations','index_meta','tenant_links','user_links','api_tokens')`).Scan(&missingRLS, &forcedRLS)
	if err != nil {
		add("rls", StatusFail, err.Error())
	} else if missingRLS != 0 {
		add("rls", StatusFail, fmt.Sprintf("%d table(s) missing ENABLE+FORCE RLS", missingRLS))
	} else {
		add("rls", StatusOK, fmt.Sprintf("%d business tables forced", forcedRLS))
	}

	for _, c := range []Check{tenantPolicyCheck(ctx, conn, cfg), ftsCheckPostgres(ctx, conn)} {
		add(c.Name, c.Status, c.Detail)
	}

	var user string
	_ = conn.QueryRow(ctx, `SELECT current_user`).Scan(&user)
	var super, bypass, inherit, exists, readonly bool
	err = conn.QueryRow(ctx, `SELECT rolsuper, rolbypassrls, rolinherit FROM pg_roles WHERE rolname = 'onemem_app'`).Scan(&super, &bypass, &inherit)
	exists = err == nil
	_ = conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onemem_readonly')`).Scan(&readonly)
	switch {
	case !exists:
		add("role", StatusFail, "role onemem_app missing; run migrate")
	case !readonly:
		add("role", StatusFail, "role onemem_readonly missing; run migrate")
	case user == "onemem_app" && (super || bypass):
		add("role", StatusFail, "onemem_app has superuser/BYPASSRLS")
	case inherit:
		add("role", StatusFail, "onemem_app inherits role privileges; run migrate")
	default:
		add("role", StatusOK, "onemem_app present, current_user="+user)
	}

	c = definerGrantsCheck(ctx, conn)
	add(c.Name, c.Status, c.Detail)

	var hasVector bool
	_ = conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_extension WHERE extname='vector')`).Scan(&hasVector)
	if !hasVector {
		add("vector", StatusFail, "extension vector missing")
	} else {
		var dim int
		var metric string
		var version int64
		err := conn.QueryRow(ctx, `SELECT embedding_dim, metric, index_version FROM onemem.index_meta WHERE id = 'default'`).Scan(&dim, &metric, &version)
		if err != nil || dim <= 0 || metric != "cosine" {
			add("vector", StatusFail, fmt.Sprintf("index_meta dim=%d metric=%s, want a positive width with cosine", dim, metric))
		} else {
			// The recorded width must be the width the columns actually store,
			// otherwise every write is silently truncated or rejected.
			mismatched := []string{}
			for _, table := range []string{"memory_facts", "entities", "skills", "procedures"} {
				var typmod int
				err := conn.QueryRow(ctx, `
					SELECT atttypmod FROM pg_attribute
					 WHERE attrelid = ('onemem.' || $1)::regclass AND attname = 'embedding'`, table).Scan(&typmod)
				if err != nil || typmod != dim {
					mismatched = append(mismatched, table)
				}
			}
			if len(mismatched) > 0 {
				add("vector", StatusFail, fmt.Sprintf("index_meta dim=%d but %v store a different width", dim, mismatched))
			} else {
				add("vector", StatusOK, fmt.Sprintf("dim=%d metric=cosine index_version=%d", dim, version))
			}
		}
	}

	// The process plane may point at a model whose width differs from the
	// index; the hub would then reject every vector it produces.
	models, err := config.LoadModels()
	if err != nil {
		add("model", StatusFail, err.Error())
	} else if e := models.Embedding; e.Configured() {
		var indexDim int
		_ = conn.QueryRow(ctx, `SELECT embedding_dim FROM onemem.index_meta WHERE id = 'default'`).Scan(&indexDim)
		if e.Dim != 0 && indexDim != 0 && e.Dim != indexDim {
			add("model", StatusFail, fmt.Sprintf("configured %s produces %d dimensions but index_meta holds %d", e.Model, e.Dim, indexDim))
		} else {
			add("model", StatusOK, fmt.Sprintf("embedding=%s dim=%d", e.Model, indexDim))
		}
	}

	var fkOK bool
	_ = conn.QueryRow(ctx, `
		SELECT EXISTS (
		  SELECT 1 FROM pg_constraint
		   WHERE conrelid = 'onemem.procedure_runs'::regclass
		     AND confdeltype = 'n')`).Scan(&fkOK)
	if !fkOK {
		add("fk-session", StatusWarn, "procedure_runs.session_id SET NULL constraint not found")
	} else {
		add("fk-session", StatusOK, "")
	}

	var branchCheck bool
	_ = conn.QueryRow(ctx, `
		SELECT EXISTS (
		  SELECT 1 FROM pg_constraint
		   WHERE conrelid = 'onemem.events'::regclass AND contype = 'c'
		     AND pg_get_constraintdef(oid) ILIKE '%branch_id%')`).Scan(&branchCheck)
	if !branchCheck {
		add("branch", StatusFail, "events.branch_id zero CHECK missing")
	} else {
		add("branch", StatusOK, "")
	}

	var epochNull int
	_ = conn.QueryRow(ctx, `SELECT count(*) FROM onemem.users WHERE epoch_cold IS NULL OR epoch_hot IS NULL`).Scan(&epochNull)
	if epochNull != 0 {
		add("epochs", StatusFail, "users with NULL epoch")
	} else {
		add("epochs", StatusOK, "")
	}

	if cfg.AuthMode != config.ModeEmbedded {
		var links int
		_ = conn.QueryRow(ctx, `SELECT count(*) FROM to_regclass('onemem.api_tokens')`).Scan(&links)
		var tenantLinks int
		_ = conn.QueryRow(ctx, `SELECT count(*) FROM to_regclass('onemem.tenant_links')`).Scan(&tenantLinks)
		if links == 0 || tenantLinks == 0 {
			add("identity", StatusFail, "api_tokens/tenant_links missing; run migrate")
		} else {
			add("identity", StatusOK, "")
		}
	}

	if cfg.AuthMode == config.ModeFederated && cfg.JWKSURL != "" {
		for _, c := range jwksReachable(ctx, cfg) {
			add(c.Name, c.Status, c.Detail)
		}
	}
	return out
}

func jwksCheck(ctx context.Context, cfg config.Config) Check {
	if len(cfg.JWKSURL) < 8 || (cfg.JWKSURL[:8] != "https://") {
		return Check{Name: "jwks", Status: StatusFail, Detail: "ONEMEM_JWKS_URL must be https"}
	}
	return Check{Name: "jwks", Status: StatusOK, Detail: "https"}
}

func checkCache(cfg config.Config) []Check {
	switch cfg.CacheDriver {
	case "redis":
		return []Check{{Name: "cache", Status: StatusFail, Detail: "redis driver is not supported in P0"}}
	case "bbolt":
		if cfg.CacheDir == "" {
			return []Check{{Name: "cache", Status: StatusFail, Detail: "bbolt needs ONEMEM_CACHE_DIR"}}
		}
		if err := os.MkdirAll(cfg.CacheDir, 0o700); err != nil {
			return []Check{{Name: "cache", Status: StatusFail, Detail: err.Error()}}
		}
		return []Check{{Name: "cache", Status: StatusOK, Detail: "bbolt"}}
	case "none":
		return []Check{{Name: "cache", Status: StatusWarn, Detail: "cache disabled"}}
	default:
		return []Check{{Name: "cache", Status: StatusOK, Detail: "auto (bbolt if dir set, else lru)"}}
	}
}

// schemaVersionCheck reports whether the applied ledger reaches `want` without
// a gap. Comparing max(version) alone would hide a missing middle migration.
func schemaVersionCheck(applied []migrate.AppliedMigration, want int) Check {
	top := migrate.ContiguousTop(applied)
	if top != want {
		return Check{Name: "schema", Status: StatusFail, Detail: fmt.Sprintf("schema v%d, want v%d", top, want)}
	}
	return Check{Name: "schema", Status: StatusOK, Detail: fmt.Sprintf("v%d", top)}
}
