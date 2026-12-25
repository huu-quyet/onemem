package doctor

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/stats"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/platform/config"
)

// maxClockSkew is the largest tolerated difference; beyond it JWT exp/nbf and seq
// ordering start to misbehave.
const maxClockSkew = 60 * time.Second

// jwksClient is a variable so tests can trust an httptest TLS certificate.
var jwksClient = http.DefaultClient

// maxTenantsChecked bounds the per-tenant policy scan so doctor stays fast on a
// large hub.
const maxTenantsChecked = 1000

func skewCheck(name, reference string, local, remote time.Time) Check {
	d := local.Sub(remote)
	if d < 0 {
		d = -d
	}
	if d >= maxClockSkew {
		return Check{Name: name, Status: StatusFail,
			Detail: fmt.Sprintf("clock differs from %s by %s (limit %s)", reference, d.Round(time.Second), maxClockSkew)}
	}
	return Check{Name: name, Status: StatusOK, Detail: fmt.Sprintf("within %s of %s", d.Round(time.Millisecond), reference)}
}

// clockCheck compares this host with the database server, the only reference
// every PostgreSQL deployment has. Embedded mode has no remote clock.
func clockCheck(ctx context.Context, conn *pgx.Conn) Check {
	var remote time.Time
	local := time.Now()
	if err := conn.QueryRow(ctx, `SELECT now()`).Scan(&remote); err != nil {
		return Check{Name: "clock", Status: StatusWarn, Detail: "cannot read database clock: " + err.Error()}
	}
	return skewCheck("clock", "database", local, remote)
}

// policyFileCheck validates the fallback policy the server would load.
func policyFileCheck(cfg config.Config) Check {
	if cfg.PolicyFile == "" {
		return Check{Name: "policy-file", Status: StatusOK, Detail: "no --policy file; built-in default"}
	}
	if _, version, err := policy.Load(cfg.PolicyFile); err != nil {
		return Check{Name: "policy-file", Status: StatusFail, Detail: err.Error()}
	} else {
		return Check{Name: "policy-file", Status: StatusOK, Detail: "valid, policy_version=" + version}
	}
}

// storageCheck proves the data dir can be written, which a read-only volume or
// wrong owner breaks only at the first spool/backup.
func storageCheck(cfg config.Config) Check {
	dir := cfg.DataDir
	st, err := os.Stat(dir)
	if err != nil {
		return Check{Name: "storage", Status: StatusWarn, Detail: "data dir does not exist yet: " + dir}
	}
	if !st.IsDir() {
		return Check{Name: "storage", Status: StatusFail, Detail: dir + " is not a directory"}
	}
	f, err := os.CreateTemp(dir, ".onemem-doctor-*")
	if err != nil {
		return Check{Name: "storage", Status: StatusFail, Detail: "data dir not writable: " + err.Error()}
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	if ceiling, ok := profileCeilingCheck(context.Background(), cfg); ok {
		if ceiling.Status != StatusOK {
			ceiling.Detail = "writable; " + ceiling.Detail
			return ceiling
		}
		return Check{Name: "storage", Status: StatusOK, Detail: "writable; " + ceiling.Detail}
	}
	return Check{Name: "storage", Status: StatusOK, Detail: "writable"}
}

// tenantPolicyCheck reads each tenant's stored policy under that tenant's RLS
// context and verifies it parses and hashes to the recorded version. A tenant
// without a row runs on the server fallback: that is deliberate when a --policy
// file is configured, and a warning (built-in defaults) when it is not.
func tenantPolicyCheck(ctx context.Context, conn *pgx.Conn, cfg config.Config) Check {
	rows, err := conn.Query(ctx, `SELECT id::text, slug FROM onemem.tenants ORDER BY slug LIMIT $1`, maxTenantsChecked)
	if err != nil {
		return Check{Name: "tenant-policy", Status: StatusFail, Detail: err.Error()}
	}
	type tenant struct{ id, slug string }
	var tenants []tenant
	for rows.Next() {
		var t tenant
		if err := rows.Scan(&t.id, &t.slug); err != nil {
			rows.Close()
			return Check{Name: "tenant-policy", Status: StatusFail, Detail: err.Error()}
		}
		tenants = append(tenants, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Check{Name: "tenant-policy", Status: StatusFail, Detail: err.Error()}
	}

	var withRow, fallback int
	var bad []string
	for _, t := range tenants {
		var raw, recorded string
		err := func() error {
			tx, err := conn.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, `SELECT set_config('onemem.tenant_id', $1, true)`, t.id); err != nil {
				return err
			}
			return tx.QueryRow(ctx,
				`SELECT policy::text, policy_version FROM onemem.tenant_policies WHERE tenant_id = $1`, t.id).Scan(&raw, &recorded)
		}()
		if err == pgx.ErrNoRows {
			fallback++
			continue
		}
		if err != nil {
			return Check{Name: "tenant-policy", Status: StatusFail, Detail: "read " + t.slug + ": " + err.Error()}
		}
		withRow++
		if _, version, perr := policy.Parse([]byte(raw)); perr != nil {
			bad = append(bad, t.slug+" (invalid)")
		} else if version != recorded {
			bad = append(bad, t.slug+" (hash mismatch)")
		}
	}
	if len(bad) > 0 {
		return Check{Name: "tenant-policy", Status: StatusFail,
			Detail: "stored policy unusable, server falls back to defaults: " + strings.Join(bad, ", ")}
	}
	detail := fmt.Sprintf("%d tenant(s) with a valid stored policy, %d on the server fallback", withRow, fallback)
	if fallback > 0 && cfg.PolicyFile == "" {
		return Check{Name: "tenant-policy", Status: StatusWarn,
			Detail: detail + "; no --policy file, so they use the built-in defaults"}
	}
	return Check{Name: "tenant-policy", Status: StatusOK, Detail: detail}
}

// ftsCheckPostgres confirms both generated tsvector columns that recall and
// the event search rely on exist.
func ftsCheckPostgres(ctx context.Context, conn *pgx.Conn) Check {
	var n int
	err := conn.QueryRow(ctx, `
		SELECT count(*) FROM information_schema.columns
		 WHERE table_schema = 'onemem'
		   AND ((table_name = 'events' AND column_name = 'content_tsv')
		     OR (table_name = 'memory_facts' AND column_name = 'statement_tsv'))`).Scan(&n)
	if err != nil {
		return Check{Name: "fts", Status: StatusFail, Detail: err.Error()}
	}
	if n != 2 {
		return Check{Name: "fts", Status: StatusFail, Detail: "events.content_tsv / memory_facts.statement_tsv missing"}
	}
	return Check{Name: "fts", Status: StatusOK, Detail: "tsvector columns present"}
}

// jwksReachable checks every key source serve would load: one per issuer, each an
// HTTPS key set or a PEM file.
func jwksReachable(ctx context.Context, cfg config.Config) []Check {
	sources := strings.Split(cfg.JWKSURL, ",")
	var out []Check
	for i, source := range sources {
		source = strings.TrimSpace(source)
		var checks []Check
		if strings.HasPrefix(source, "https://") {
			checks = keySetReachable(ctx, source)
		} else if _, err := auth.NewJWKS(source); err != nil {
			checks = []Check{{Name: "jwks", Status: StatusFail, Detail: err.Error()}}
		} else {
			checks = []Check{{Name: "jwks", Status: StatusOK, Detail: "PEM file"}}
		}
		if len(sources) > 1 {
			for j := range checks {
				checks[j].Name += fmt.Sprintf("-%d", i+1)
			}
		}
		out = append(out, checks...)
	}
	return out
}

// keySetReachable fetches one key set, requires at least one key and, since the
// response carries the issuer's clock in `Date`, checks skew against it too.
func keySetReachable(ctx context.Context, source string) []Check {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return []Check{{Name: "jwks", Status: StatusFail, Detail: err.Error()}}
	}
	local := time.Now()
	resp, err := jwksClient.Do(req)
	if err != nil {
		return []Check{{Name: "jwks", Status: StatusFail, Detail: "unreachable: " + err.Error()}}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return []Check{{Name: "jwks", Status: StatusFail, Detail: fmt.Sprintf("HTTP %d", resp.StatusCode)}}
	}
	var doc struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&doc); err != nil || len(doc.Keys) == 0 {
		return []Check{{Name: "jwks", Status: StatusFail, Detail: "response has no keys"}}
	}
	out := []Check{{Name: "jwks", Status: StatusOK, Detail: fmt.Sprintf("%d key(s)", len(doc.Keys))}}
	if date, err := http.ParseTime(resp.Header.Get("Date")); err == nil {
		out = append(out, skewCheck("clock-issuer", "JWKS host", local, date))
	}
	return out
}

// Profile ceilings are order-of-magnitude guards, not capacity planning: they
// make a dev instance that grew into a shared hub visible in `onemem doctor`
// before it becomes a performance surprise. Counts come from internal/adapter/stats so
// the check never depends on machine speed.
type profileCeiling struct {
	Profile string
	Events  int64
	Facts   int64
	Size    int64
}

var (
	devCeiling  = profileCeiling{Profile: "dev", Events: 50_000, Facts: 10_000, Size: 500 << 20}
	teamCeiling = profileCeiling{Profile: "team", Events: 1_000_000, Facts: 250_000, Size: 20 << 30}
)

func ceilingFor(cfg config.Config) profileCeiling {
	if cfg.AuthMode == config.ModeEmbedded {
		return devCeiling
	}
	return teamCeiling
}

// evaluateCeilings compares stored counts with a profile ceiling and returns a
// warning check when any count is over budget.
func evaluateCeilings(ceiling profileCeiling, s stats.Stats) Check {
	detail := fmt.Sprintf("%s: %d/%d events, %d/%d facts, %.1f/%.0f MiB",
		ceiling.Profile, s.Events, ceiling.Events, s.Facts, ceiling.Facts,
		float64(s.DBSizeBytes)/(1<<20), float64(ceiling.Size)/(1<<20))
	var over []string
	if s.Events > ceiling.Events {
		over = append(over, "events")
	}
	if s.Facts > ceiling.Facts {
		over = append(over, "facts")
	}
	if s.DBSizeBytes > ceiling.Size {
		over = append(over, "size")
	}
	if len(over) > 0 {
		return Check{Name: "profile-ceiling", Status: StatusWarn, Detail: "over " + strings.Join(over, ", ") + " ceiling; " + detail}
	}
	return Check{Name: "profile-ceiling", Status: StatusOK, Detail: detail}
}

// profileCeilingCheck reports the stored counts against the active profile
// ceiling. A missing or unreadable database is reported as unknown rather than
// failing the doctor run: checkPostgres already reports that.
func profileCeilingCheck(ctx context.Context, cfg config.Config) (Check, bool) {
	ceiling := ceilingFor(cfg)
	if cfg.DBURL == "" {
		return Check{}, false
	}
	// Row-level security scopes PostgreSQL tables per tenant, so counts are
	// only meaningful with an explicit --tenant. Without one, skip the check
	// instead of warning: a warn makes an otherwise healthy deployment exit 1.
	if cfg.TenantSlug == "" {
		return Check{}, false
	}
	s, err := stats.Postgres(ctx, cfg.DBURL, cfg.TenantSlug)

	if err != nil {
		return Check{Name: "profile-ceiling", Status: StatusWarn, Detail: "counts unavailable: " + err.Error()}, true
	}
	return evaluateCeilings(ceiling, s), true
}
