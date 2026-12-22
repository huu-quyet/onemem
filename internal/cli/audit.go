package cli

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain/audit"
)

func newAuditCmd() *cobra.Command {
	var dbURL, tenant string
	var asJSON bool
	cmd := &cobra.Command{Use: "audit", Short: "Inspect the tamper-evident audit log"}

	verify := &cobra.Command{
		Use:   "verify",
		Short: "Walk a tenant's audit hash chain and report the first broken link",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			dbURL = cmp.Or(dbURL, os.Getenv("ONEMEM_DB_URL"))
			if dbURL == "" {
				return fmt.Errorf("--db-url or ONEMEM_DB_URL is required")
			}
			st, err := postgres.Open(ctx, dbURL)
			if err != nil {
				return err
			}
			defer st.Close()
			tenantID, err := st.TenantBySlug(ctx, tenant)
			if err != nil {
				return fmt.Errorf("resolve tenant %q: %w", tenant, err)
			}
			rows, err := st.AuditChain(ctx, tenantID)
			if err != nil {
				return err
			}
			head, brk := audit.Verify(tenantID, rows)
			if asJSON {
				out := map[string]any{
					"tenant": tenant, "tenant_id": tenantID, "rows": len(rows),
					"head": head, "ok": brk == nil,
				}
				if brk != nil {
					out["broken_at"] = brk.Seq
					out["reason"] = brk.Reason
				}
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				if err := enc.Encode(out); err != nil {
					return err
				}
			} else {
				fmt.Printf("tenant: %s\n", tenant)
				fmt.Printf("rows: %d\n", len(rows))
				fmt.Printf("head: %s\n", head)
				if brk == nil {
					fmt.Println("audit chain ok")
				}
			}
			if brk != nil {
				if !asJSON {
					fmt.Fprintf(os.Stderr, "audit chain broken at chain_seq %d: %s\n", brk.Seq, brk.Reason)
				}
				return exitError{code: 1}
			}
			return nil
		},
	}
	verify.Flags().StringVar(&tenant, "tenant", "", "tenant slug")
	verify.Flags().StringVar(&dbURL, "db-url", "", "PostgreSQL connection string (default ONEMEM_DB_URL)")
	verify.Flags().BoolVar(&asJSON, "json", false, "print a machine-readable result")
	_ = verify.MarkFlagRequired("tenant")

	cmd.AddCommand(verify)
	return cmd
}
