package doctor

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Options carries inputs that are not part of the process configuration.
type Options struct {
	// ReadonlyDBURL (ONEMEM_READONLY_DB_URL) is the connection doctor uses for its
	// catalog and schema probes. ONEMEM_DB_URL is then only used to inspect the
	// identity `serve` would run as. Empty probes through ONEMEM_DB_URL.
	ReadonlyDBURL string
}

// sessionRole describes the role a connection authenticated as.
type sessionRole struct {
	name        string
	super       bool
	bypassRLS   bool
	ownsTables  bool
	appMember   bool
	readMember  bool
	readInherit bool
}

// readSessionRole inspects session_user, which SET ROLE does not change: it is
// the credential in the DSN, so it is what a leaked DSN would grant.
// Ownership counts membership in the owning role too, because a member can
// SET ROLE to the owner and disable row level security.
func readSessionRole(ctx context.Context, conn *pgx.Conn) (sessionRole, error) {
	var r sessionRole
	err := conn.QueryRow(ctx, `
		SELECT r.rolname::text, r.rolsuper, r.rolbypassrls,
		       EXISTS (SELECT 1 FROM pg_class c
		                 JOIN pg_namespace n ON n.oid = c.relnamespace
		                WHERE n.nspname = 'onemem' AND c.relkind IN ('r', 'p')
		                  AND pg_has_role(r.oid, c.relowner, 'MEMBER'))
		       OR EXISTS (SELECT 1 FROM pg_roles o WHERE o.rolname = 'onemem_owner'
		                  AND pg_has_role(r.oid, o.oid, 'MEMBER')),
		       EXISTS (SELECT 1 FROM pg_roles a WHERE a.rolname = 'onemem_app'
		                  AND pg_has_role(r.oid, a.oid, 'MEMBER')),
		       EXISTS (SELECT 1 FROM pg_roles o WHERE o.rolname = 'onemem_readonly'
		                  AND pg_has_role(r.oid, o.oid, 'MEMBER')),
		       EXISTS (SELECT 1 FROM pg_roles o WHERE o.rolname = 'onemem_readonly'
		                  AND pg_has_role(r.oid, o.oid, 'USAGE'))
		  FROM pg_roles r
		 WHERE r.rolname = session_user`).
		Scan(&r.name, &r.super, &r.bypassRLS, &r.ownsTables, &r.appMember, &r.readMember, &r.readInherit)
	if err != nil {
		return sessionRole{}, fmt.Errorf("read session_user: %w", err)
	}
	return r, nil
}

// ownerReasons lists why a role can bypass tenant isolation.
func (r sessionRole) ownerReasons() []string {
	var why []string
	if r.super {
		why = append(why, "SUPERUSER")
	}
	if r.bypassRLS {
		why = append(why, "BYPASSRLS")
	}
	if r.ownsTables {
		why = append(why, "owns onemem tables")
	}
	return why
}

// servingRoleCheck fails unless ONEMEM_DB_URL authenticates as a dedicated login
// that serve can run as: no owner powers, not the shared onemem_app role, and
// a member of onemem_app so `SET ROLE onemem_app` succeeds.
func servingRoleCheck(r sessionRole) Check {
	const name = "login-role"
	if why := r.ownerReasons(); len(why) > 0 {
		return Check{Name: name, Status: StatusFail, Detail: fmt.Sprintf(
			"ONEMEM_DB_URL session_user=%s is an owner (%s); serve needs a login that is only a member of onemem_app and onemem_readonly",
			r.name, strings.Join(why, ", "))}
	}
	if r.name == "onemem_app" {
		return Check{Name: name, Status: StatusFail, Detail: "ONEMEM_DB_URL connects as the shared onemem_app role; serve needs a dedicated login"}
	}
	if !r.appMember {
		return Check{Name: name, Status: StatusFail, Detail: fmt.Sprintf(
			"ONEMEM_DB_URL session_user=%s is not a member of onemem_app; serve cannot SET ROLE onemem_app", r.name)}
	}
	return Check{Name: name, Status: StatusOK, Detail: "session_user=" + r.name + " (dedicated login)"}
}

// readonlyRoleCheck fails unless ONEMEM_READONLY_DB_URL really is read-only.
func readonlyRoleCheck(r sessionRole) Check {
	const name = "readonly-role"
	if why := r.ownerReasons(); len(why) > 0 {
		return Check{Name: name, Status: StatusFail, Detail: fmt.Sprintf(
			"ONEMEM_READONLY_DB_URL session_user=%s is an owner (%s)", r.name, strings.Join(why, ", "))}
	}
	if r.appMember {
		return Check{Name: name, Status: StatusFail, Detail: fmt.Sprintf(
			"ONEMEM_READONLY_DB_URL session_user=%s is a member of onemem_app and can write", r.name)}
	}
	if !r.readMember {
		return Check{Name: name, Status: StatusFail, Detail: fmt.Sprintf(
			"ONEMEM_READONLY_DB_URL session_user=%s is not a member of onemem_readonly", r.name)}
	}
	return Check{Name: name, Status: StatusOK, Detail: "session_user=" + r.name}
}

// assumeReadonly lets a NOINHERIT login (the documented serving login) run
// the catalog probes: it holds no privileges until it switches role, and the
// probes only need onemem_readonly. Owners and inheriting roles stay as they
// are.
func assumeReadonly(ctx context.Context, conn *pgx.Conn, r sessionRole) error {
	if r.super || !r.readMember || r.readInherit {
		return nil
	}
	if _, err := conn.Exec(ctx, "SET ROLE onemem_readonly"); err != nil {
		return fmt.Errorf("set role onemem_readonly: %w", err)
	}
	return nil
}

// definerGrantsCheck fails when the read-only role (directly or through
// PUBLIC) may execute a SECURITY DEFINER function in the onemem schema. Those
// functions run as the owner, and several write identity rows.
func definerGrantsCheck(ctx context.Context, conn *pgx.Conn) Check {
	const name = "definer-grants"
	var exposed string
	err := conn.QueryRow(ctx, `
		SELECT coalesce(string_agg(p.oid::regprocedure::text, ', ' ORDER BY p.oid::regprocedure::text), '')
		  FROM pg_proc p
		  JOIN pg_namespace n ON n.oid = p.pronamespace
		 WHERE n.nspname = 'onemem' AND p.prosecdef
		   AND has_function_privilege('onemem_readonly', p.oid, 'EXECUTE')`).Scan(&exposed)
	switch {
	case err != nil:
		return Check{Name: name, Status: StatusFail, Detail: "cannot inspect function grants: " + err.Error()}
	case exposed != "":
		return Check{Name: name, Status: StatusFail, Detail: "onemem_readonly (or PUBLIC) can execute security-definer " + exposed + "; run migrate"}
	default:
		return Check{Name: name, Status: StatusOK, Detail: "no security-definer function executable by onemem_readonly or PUBLIC"}
	}
}
