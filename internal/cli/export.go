package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/usecase/export"
)

func newExportCmd() *cobra.Command {
	var (
		format string
		out    string
		dbURL  string
	)
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Export memory as markdown or JSON (read-only, embedded profile)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load(config.Overrides{DBURL: dbURL})
			if err != nil {
				return err
			}
			if cfg.AuthMode != config.ModeEmbedded {
				return errorsMode("export")
			}
			ctx := cmd.Context()
			st, err := postgres.Open(ctx, cfg.DBURL)
			if err != nil {
				return err
			}
			defer st.Close()
			scope := domain.Scope{TenantID: auth.SeedTenantID, UserID: auth.SeedUserID}
			n, err := export.Run(ctx, st, scope, export.Options{Format: format, OutDir: out})
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "exported %d file(s) to %s\n", n, out)
			return nil
		},
	}
	cmd.Flags().StringVar(&format, "format", "markdown", "markdown|json")
	cmd.Flags().StringVar(&dbURL, "db-url", "", "PostgreSQL connection string")
	cmd.Flags().StringVar(&out, "out", "", "output directory (default exports/<timestamp>)")
	return cmd
}

func errorsMode(what string) error {
	return fmt.Errorf("%s requires ONEMEM_AUTH_MODE=embedded (the local single-user profile)", what)
}
