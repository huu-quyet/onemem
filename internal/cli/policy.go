package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/policy"
)

// openPolicyAdmin needs the owner DSN. Unlike tenant/user/token it works in
// every PostgreSQL mode, because federated tenants carry policy too.
func openPolicyAdmin(ctx context.Context, dbURL string) (*postgres.Admin, error) {
	if dbURL == "" {
		dbURL = os.Getenv("ONEMEM_DB_URL")
	}
	if dbURL == "" {
		return nil, fmt.Errorf("ONEMEM_DB_URL is required: tenant policy lives in PostgreSQL; " +
			"embedded mode reads onemem.json through `onemem serve --policy`")
	}
	return postgres.OpenAdmin(ctx, dbURL)
}

func newPolicyCmd() *cobra.Command {
	var dbURL string
	cmd := &cobra.Command{Use: "policy", Short: "Apply or show the memory policy (onemem.json)"}
	cmd.PersistentFlags().StringVar(&dbURL, "db-url", "", "PostgreSQL owner connection string")

	var applyTenant, applyFile string
	apply := &cobra.Command{
		Use:   "apply",
		Short: "Validate a policy file and store it for a tenant (idempotent by hash)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			raw, err := os.ReadFile(applyFile)
			if err != nil {
				return fmt.Errorf("read policy: %w", err)
			}
			p, version, err := policy.Parse(raw)
			if err != nil {
				return err
			}
			// Store the canonical encoding, not the operator's formatting.
			canonical, err := json.Marshal(p)
			if err != nil {
				return err
			}
			a, err := openPolicyAdmin(cmd.Context(), dbURL)
			if err != nil {
				return err
			}
			defer a.Close(cmd.Context())
			changed, err := a.ApplyTenantPolicy(cmd.Context(), applyTenant, canonical, version, "cli")
			if err != nil {
				return err
			}
			if changed {
				fmt.Printf("applied policy_version=%s tenant=%s\n", version, applyTenant)
			} else {
				fmt.Printf("unchanged policy_version=%s tenant=%s\n", version, applyTenant)
			}
			return nil
		},
	}
	apply.Flags().StringVar(&applyTenant, "tenant", "", "tenant slug")
	apply.Flags().StringVar(&applyFile, "file", "", "path to onemem.json")
	_ = apply.MarkFlagRequired("tenant")
	_ = apply.MarkFlagRequired("file")

	var showTenant, showFile string
	show := &cobra.Command{
		Use:   "show",
		Short: "Print the policy a tenant runs on, validate a local file, or print the built-in default",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if showTenant != "" && showFile != "" {
				return fmt.Errorf("pass --tenant or --file, not both")
			}
			if showTenant == "" { // Load answers an empty path with the default
				source := "file"
				if showFile == "" {
					source = "default"
				}
				p, version, err := policy.Load(showFile)
				if err != nil {
					return err
				}
				return printPolicy(version, source, p)
			}
			a, err := openPolicyAdmin(cmd.Context(), dbURL)
			if err != nil {
				return err
			}
			defer a.Close(cmd.Context())
			row, found, err := a.ShowTenantPolicy(cmd.Context(), showTenant)
			if err != nil {
				return err
			}
			if !found {
				def := policy.Default()
				v, err := policy.Version(def)
				if err != nil {
					return err
				}
				fmt.Fprintf(os.Stderr, "tenant %q has no stored policy; showing the built-in default\n", showTenant)
				return printPolicy(v, "default", def)
			}
			p, version, err := policy.Parse(row.Policy)
			if err != nil {
				return fmt.Errorf("stored policy is invalid for this binary: %w", err)
			}
			return printPolicy(version, "tenant_policies", p)
		},
	}
	show.Flags().StringVar(&showTenant, "tenant", "", "tenant slug")
	show.Flags().StringVar(&showFile, "file", "", "local onemem.json to validate")

	cmd.AddCommand(apply, show, newPolicyProjectCmd(&dbURL))
	return cmd
}

// newPolicyProjectCmd manages the project layer. A project policy can only
// narrow the tenant policy it sits under.
func newPolicyProjectCmd(dbURL *string) *cobra.Command {
	cmd := &cobra.Command{Use: "project", Short: "Manage project-scoped policy narrowing"}

	var applyTenant, applyKey, applyFile string
	apply := &cobra.Command{
		Use:   "apply",
		Short: "Validate a policy file and bind it to a project scope key",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			raw, err := os.ReadFile(applyFile)
			if err != nil {
				return fmt.Errorf("read policy: %w", err)
			}
			p, version, err := policy.Parse(raw)
			if err != nil {
				return err
			}
			if applyKey == "" || !domain.ValidateScopeKey(applyKey) {
				return fmt.Errorf("scope key must be prj_ followed by 16 lowercase hex characters, got %q", applyKey)
			}
			canonical, err := json.Marshal(p)
			if err != nil {
				return err
			}
			a, err := openPolicyAdmin(cmd.Context(), *dbURL)
			if err != nil {
				return err
			}
			defer a.Close(cmd.Context())
			changed, err := a.ApplyProjectPolicy(cmd.Context(), applyTenant, applyKey, canonical, version, "cli")
			if err != nil {
				return err
			}
			if changed {
				fmt.Printf("applied project policy_version=%s tenant=%s scope_key=%s\n", version, applyTenant, applyKey)
			} else {
				fmt.Printf("unchanged project policy_version=%s tenant=%s scope_key=%s\n", version, applyTenant, applyKey)
			}
			return nil
		},
	}
	apply.Flags().StringVar(&applyTenant, "tenant", "", "tenant slug")
	apply.Flags().StringVar(&applyKey, "scope-key", "", "project scope key (prj_ + 16 hex)")
	apply.Flags().StringVar(&applyFile, "file", "", "path to a policy file")
	_ = apply.MarkFlagRequired("tenant")
	_ = apply.MarkFlagRequired("scope-key")
	_ = apply.MarkFlagRequired("file")

	var showTenant, showKey string
	show := &cobra.Command{
		Use:   "show",
		Short: "Print the stored project policy",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openPolicyAdmin(cmd.Context(), *dbURL)
			if err != nil {
				return err
			}
			defer a.Close(cmd.Context())
			row, found, err := a.ShowProjectPolicy(cmd.Context(), showTenant, showKey)
			if err != nil {
				return err
			}
			if !found {
				return fmt.Errorf("tenant %q has no policy for %s", showTenant, showKey)
			}
			p, version, err := policy.Parse(row.Policy)
			if err != nil {
				return fmt.Errorf("stored project policy is invalid for this binary: %w", err)
			}
			return printPolicy(version+" (narrowed)", "project_policies", p)
		},
	}
	show.Flags().StringVar(&showTenant, "tenant", "", "tenant slug")
	show.Flags().StringVar(&showKey, "scope-key", "", "project scope key")
	_ = show.MarkFlagRequired("tenant")
	_ = show.MarkFlagRequired("scope-key")

	cmd.AddCommand(apply, show)
	return cmd
}

func printPolicy(version, source string, p policy.Policy) error {
	out, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	fmt.Printf("# source=%s policy_version=%s\n%s\n", source, version, out)
	return nil
}
