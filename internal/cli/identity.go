package cli

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/platform/config"
)

// openAdmin refuses unless the process is configured for hub-managed mode and
// has an owner DSN: identity administration never runs under the app role.
func openAdmin(dbURL *string) (*postgres.Admin, error) {
	if config.Mode(os.Getenv("ONEMEM_AUTH_MODE")) != config.ModeHubManaged {
		return nil, fmt.Errorf("mode_not_supported: tenant/user/token commands require ONEMEM_AUTH_MODE=hub_managed")
	}
	dsn := *dbURL
	if dsn == "" {
		dsn = os.Getenv("ONEMEM_DB_URL")
	}
	if dsn == "" {
		return nil, fmt.Errorf("ONEMEM_DB_URL is required")
	}
	return postgres.OpenAdmin(context.Background(), dsn)
}

// openOwner connects as the database owner without the hub-managed gate. It is
// only for onboarding commands such as `tenant import`, which run while the
// process may still be configured for embedded mode.
func openOwner(dbURL string) (*postgres.Admin, error) {
	dsn := ownerDSN(dbURL)
	if dsn == "" {
		return nil, fmt.Errorf("ONEMEM_ADMIN_DB_URL or --db-url is required")
	}
	return postgres.OpenAdmin(context.Background(), dsn)
}

// ownerDSN is the flag, else the owner's connection, else the server's.
func ownerDSN(flag string) string {
	if flag != "" {
		return flag
	}
	if dsn := os.Getenv("ONEMEM_ADMIN_DB_URL"); dsn != "" {
		return dsn
	}
	return os.Getenv("ONEMEM_DB_URL")
}

func newTenantCmd() *cobra.Command {
	var dbURL string
	cmd := &cobra.Command{Use: "tenant", Short: "Manage tenants (hub-managed mode)"}
	cmd.PersistentFlags().StringVar(&dbURL, "db-url", "", "PostgreSQL owner connection string")

	var slug, name string
	create := &cobra.Command{
		Use:   "create",
		Short: "Create a tenant",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openAdmin(&dbURL)
			if err != nil {
				return err
			}
			defer a.Close(cmd.Context())
			id, err := a.CreateTenant(cmd.Context(), slug, name)
			if err != nil {
				return err
			}
			fmt.Println(id)
			return nil
		},
	}
	create.Flags().StringVar(&slug, "slug", "", "tenant slug")
	create.Flags().StringVar(&name, "name", "", "display name")
	_ = create.MarkFlagRequired("slug")
	_ = create.MarkFlagRequired("name")

	var disableSlug string
	disable := &cobra.Command{
		Use:   "disable",
		Short: "Disable a tenant and all its credentials",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openAdmin(&dbURL)
			if err != nil {
				return err
			}
			defer a.Close(cmd.Context())
			return a.DisableTenant(cmd.Context(), disableSlug)
		},
	}
	disable.Flags().StringVar(&disableSlug, "slug", "", "tenant slug")
	_ = disable.MarkFlagRequired("slug")

	var renameFrom, renameTo string
	rename := &cobra.Command{
		Use:   "rename",
		Short: "Rename a tenant slug; the uuid and all rows stay the same",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openAdmin(&dbURL)
			if err != nil {
				return err
			}
			defer a.Close(cmd.Context())
			if err := a.RenameTenant(cmd.Context(), renameFrom, renameTo); err != nil {
				return err
			}
			fmt.Printf("%s -> %s\n", renameFrom, renameTo)
			return nil
		},
	}
	rename.Flags().StringVar(&renameFrom, "slug", "", "current tenant slug")
	rename.Flags().StringVar(&renameTo, "to", "", "new tenant slug")
	_ = rename.MarkFlagRequired("slug")
	_ = rename.MarkFlagRequired("to")

	cmd.AddCommand(create, disable, rename)
	return cmd
}

func newUserCmd() *cobra.Command {
	var dbURL string
	cmd := &cobra.Command{Use: "user", Short: "Manage users (hub-managed mode)"}
	cmd.PersistentFlags().StringVar(&dbURL, "db-url", "", "PostgreSQL owner connection string")

	var tenant, ref, name, kind string
	create := &cobra.Command{
		Use:   "create",
		Short: "Create a user or service principal in a tenant",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openAdmin(&dbURL)
			if err != nil {
				return err
			}
			defer a.Close(cmd.Context())
			id, err := a.CreateUserKind(cmd.Context(), tenant, ref, name, kind)
			if err != nil {
				return err
			}
			fmt.Println(id)
			return nil
		},
	}
	create.Flags().StringVar(&tenant, "tenant", "", "tenant slug")
	create.Flags().StringVar(&ref, "external-ref", "", "user reference (unique per tenant)")
	create.Flags().StringVar(&name, "name", "", "display name")
	create.Flags().StringVar(&kind, "kind", "user", "user or service")
	_ = create.MarkFlagRequired("tenant")
	_ = create.MarkFlagRequired("external-ref")
	_ = create.MarkFlagRequired("name")

	var disableTenant, disableRef string
	disable := &cobra.Command{
		Use:   "disable",
		Short: "Disable a user",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openAdmin(&dbURL)
			if err != nil {
				return err
			}
			defer a.Close(cmd.Context())
			return a.DisableUser(cmd.Context(), disableTenant, disableRef)
		},
	}
	disable.Flags().StringVar(&disableTenant, "tenant", "", "tenant slug")
	disable.Flags().StringVar(&disableRef, "external-ref", "", "user reference")
	_ = disable.MarkFlagRequired("tenant")
	_ = disable.MarkFlagRequired("external-ref")

	cmd.AddCommand(create, disable)
	return cmd
}

func newTokenCmd() *cobra.Command {
	var dbURL string
	cmd := &cobra.Command{Use: "token", Short: "Manage API tokens (hub-managed mode)"}
	cmd.PersistentFlags().StringVar(&dbURL, "db-url", "", "PostgreSQL owner connection string")

	var tenant, user, name, scopeList, ttl string
	create := &cobra.Command{
		Use:   "create",
		Short: "Create an API token; the key is printed once",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openAdmin(&dbURL)
			if err != nil {
				return err
			}
			defer a.Close(cmd.Context())
			d, err := parseTTL(ttl)
			if err != nil {
				return err
			}
			scopes, err := parseTokenScopes(scopeList)
			if err != nil {
				return err
			}
			token, prefix, id, err := a.CreateToken(cmd.Context(), tenant, user, name, scopes, d)
			if err != nil {
				return err
			}
			fmt.Printf("token: %s\n", token)
			fmt.Printf("prefix: %s\n", prefix)
			fmt.Printf("id: %s\n", id)
			fmt.Fprintln(os.Stderr, "Save the token now; it will not be shown again.")
			return nil
		},
	}
	create.Flags().StringVar(&tenant, "tenant", "", "tenant slug")
	create.Flags().StringVar(&user, "user", "", "user external_ref")
	create.Flags().StringVar(&name, "name", "", "token name")
	create.Flags().StringVar(&scopeList, "scopes", "", "comma-separated scopes (default memory.read,memory.write; memory.curate, memory.share and memory.forget only when listed)")
	create.Flags().StringVar(&ttl, "ttl", "90d", "time-to-live, e.g. 90d, 12h, 0 = never")
	_ = create.MarkFlagRequired("tenant")
	_ = create.MarkFlagRequired("user")
	_ = create.MarkFlagRequired("name")

	var rotatePrefix, overlap, rotateTTL string
	rotate := &cobra.Command{
		Use:   "rotate",
		Short: "Issue a replacement token and keep the old one valid for an overlap window",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openAdmin(&dbURL)
			if err != nil {
				return err
			}
			defer a.Close(cmd.Context())
			window, err := time.ParseDuration(overlap)
			if err != nil {
				return fmt.Errorf("invalid overlap %q: %w", overlap, err)
			}
			d, err := parseTTL(rotateTTL)
			if err != nil {
				return err
			}
			token, newPrefix, id, oldExpires, err := a.RotateToken(cmd.Context(), rotatePrefix, window, d)
			if err != nil {
				return err
			}
			old := "revoked immediately"
			if oldExpires != nil {
				old = "valid until " + oldExpires.UTC().Format(time.RFC3339)
			}
			fmt.Printf("token: %s\n", token)
			fmt.Printf("prefix: %s\n", newPrefix)
			fmt.Printf("id: %s\n", id)
			fmt.Printf("old_prefix: %s\n", rotatePrefix)
			fmt.Printf("old_status: %s\n", old)
			fmt.Fprintln(os.Stderr, "Save the token now; it will not be shown again.")
			return nil
		},
	}
	rotate.Flags().StringVar(&rotatePrefix, "prefix", "", "prefix of the token to rotate")
	rotate.Flags().StringVar(&overlap, "overlap", "24h", "how long the old token keeps working")
	rotate.Flags().StringVar(&rotateTTL, "ttl", "90d", "time-to-live of the new token, e.g. 90d, 12h, 0 = never")
	_ = rotate.MarkFlagRequired("prefix")

	var prefix string
	revoke := &cobra.Command{
		Use:   "revoke",
		Short: "Revoke a token by prefix",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openAdmin(&dbURL)
			if err != nil {
				return err
			}
			defer a.Close(cmd.Context())
			return a.RevokeToken(cmd.Context(), prefix)
		},
	}
	revoke.Flags().StringVar(&prefix, "prefix", "", "token prefix")
	_ = revoke.MarkFlagRequired("prefix")

	var listTenant string
	list := &cobra.Command{
		Use:   "list",
		Short: "List tokens for a tenant",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openAdmin(&dbURL)
			if err != nil {
				return err
			}
			defer a.Close(cmd.Context())
			rows, err := a.ListTokens(cmd.Context(), listTenant)
			if err != nil {
				return err
			}
			for _, r := range rows {
				used := "-"
				if r.LastUsed != nil {
					used = r.LastUsed.Format(time.RFC3339)
				}
				state := "active"
				if r.RevokedAt != nil {
					state = "revoked"
				}
				fmt.Printf("%s\t%s\t%s\t%s\t%s\n", r.Prefix, r.Name, strings.Join(r.Scopes, ","), state, used)
			}
			return nil
		},
	}
	list.Flags().StringVar(&listTenant, "tenant", "", "tenant slug")
	_ = list.MarkFlagRequired("tenant")

	cmd.AddCommand(create, rotate, revoke, list)
	return cmd
}

// parseTTL accepts Go durations plus d/w suffixes; "0" means no expiry.
func parseTTL(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "0" {
		return 0, nil
	}
	if n, err := strconv.Atoi(s); err == nil {
		return time.Duration(n) * 24 * time.Hour, nil
	}
	unit := s[len(s)-1]
	if unit == 'd' || unit == 'w' {
		n, err := strconv.Atoi(s[:len(s)-1])
		if err != nil {
			return 0, fmt.Errorf("invalid ttl %q", s)
		}
		if unit == 'd' {
			return time.Duration(n) * 24 * time.Hour, nil
		}
		return time.Duration(n) * 7 * 24 * time.Hour, nil
	}
	return time.ParseDuration(s)
}
