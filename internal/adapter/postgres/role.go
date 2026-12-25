package postgres

import (
	"context"
	"fmt"
)

// ServingRole is the pair of database identities a serve process runs under:
// session_user is who authenticated, current_user is onemem_app after the
// connection pins it.
type ServingRole struct {
	Session       string
	Current       string
	SessionSuper  bool
	SessionBypass bool
	// SessionOwner is true for the schema owner and for a member of its role: both
	// can switch to the owner, whose policy shows every tenant.
	SessionOwner bool
}

// ReadServingRole reports the identities of an open connection.
func (s *Store) ReadServingRole(ctx context.Context) (ServingRole, error) {
	var r ServingRole
	err := s.pool.QueryRow(ctx, `
		SELECT session_user::text, current_user::text,
		       coalesce((SELECT rolsuper FROM pg_roles WHERE rolname = session_user), false),
		       coalesce((SELECT rolbypassrls FROM pg_roles WHERE rolname = session_user), false),
		       EXISTS (SELECT 1 FROM pg_class c
		                WHERE c.relnamespace = 'onemem'::regnamespace AND c.relkind IN ('r', 'p')
		                  AND pg_has_role(session_user, c.relowner, 'MEMBER'))
		       OR EXISTS (SELECT 1 FROM pg_roles o WHERE o.rolname = 'onemem_owner'
		                  AND pg_has_role(session_user, o.oid, 'MEMBER'))`).
		Scan(&r.Session, &r.Current, &r.SessionSuper, &r.SessionBypass, &r.SessionOwner)
	if err != nil {
		return ServingRole{}, fmt.Errorf("read serving role: %w", err)
	}
	return r, nil
}

// CheckServingRole refuses to serve from an owner connection. Row level
// security is only sound when the process cannot bypass it, and an owner DSN
// would keep that power one SET ROLE away from every query.
func CheckServingRole(ctx context.Context, s *Store) error {
	r, err := s.ReadServingRole(ctx)
	if err != nil {
		return err
	}
	if r.Current != "onemem_app" {
		return fmt.Errorf("serve must run as onemem_app, got current_user=%q", r.Current)
	}
	if r.SessionSuper || r.SessionBypass {
		return fmt.Errorf("serve must not use an owner dsn: session_user=%q has SUPERUSER or BYPASSRLS; connect with a login that is only a member of onemem_app and onemem_readonly", r.Session)
	}
	if r.SessionOwner {
		return fmt.Errorf("serve must not use an owner dsn: session_user=%q owns the onemem schema or is a member of its owner; connect with a login that is only a member of onemem_app and onemem_readonly", r.Session)
	}
	if r.Session == "onemem_app" {
		return fmt.Errorf("serve must connect with a dedicated login, not the shared onemem_app role")
	}
	return nil
}
