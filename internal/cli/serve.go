package cli

import (
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/huu-quyet/onemem/internal/adapter/postgres/migrate"
	"github.com/huu-quyet/onemem/internal/app"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/platform/config"
)

func newServeCmd() *cobra.Command {
	var listen, dbURL, policyFile string
	var purgeInterval, retentionWindow time.Duration
	var untilStdinCloses bool
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Run the HTTP server",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(config.Overrides{
				ListenAddr: listen, DBURL: dbURL, PolicyFile: policyFile,
			})
			if err != nil {
				return err
			}
			pol, version, err := policy.Load(cfg.PolicyFile)
			if err != nil {
				return err
			}
			models, err := config.LoadModels()
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			if untilStdinCloses {
				go func() {
					_, _ = io.Copy(io.Discard, os.Stdin)
					stop()
				}()
			}
			return app.Serve(ctx, app.Options{
				Config: cfg, Models: models, Policy: pol, PolicyVersion: version,
				PurgeInterval: purgeInterval, RetentionWindow: retentionWindow,
			})
		},
	}
	cmd.Flags().StringVar(&listen, "listen", "", "listen address (overrides ONEMEM_LISTEN_ADDR)")
	cmd.Flags().StringVar(&dbURL, "db-url", "", "PostgreSQL connection string")
	cmd.Flags().StringVar(&policyFile, "policy", "", "path to onemem.json")
	cmd.Flags().BoolVar(&untilStdinCloses, "until-stdin-closes", false, "stop when standard input ends, so that a program that started the server cannot leave it behind")
	cmd.Flags().DurationVar(&purgeInterval, "purge-interval", time.Hour, "how often to purge short-retention rows (0 disables)")
	cmd.Flags().DurationVar(&retentionWindow, "retention-window", 168*time.Hour, "age after which short-retention rows are purged")
	return cmd
}

func newMigrateCmd() *cobra.Command {
	var dbURL string
	cmd := &cobra.Command{
		Use:   "migrate",
		Short: "Apply schema migrations",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			// The server's login cannot create tables, so the owner's DSN wins
			// where both are set, as in the systemd unit.
			for _, name := range []string{"ONEMEM_ADMIN_DB_URL", "ONEMEM_DB_URL"} {
				if dbURL == "" {
					dbURL = os.Getenv(name)
				}
			}
			if dbURL == "" {
				return fmt.Errorf("--db-url, ONEMEM_ADMIN_DB_URL or ONEMEM_DB_URL is required")
			}
			res, err := migrate.RunPostgres(ctx, dbURL)
			if err != nil {
				return err
			}
			fmt.Printf("applied %v\n", res.Applied)
			return nil
		},
	}
	cmd.Flags().StringVar(&dbURL, "db-url", "", "PostgreSQL connection string of the schema owner (default ONEMEM_ADMIN_DB_URL, then ONEMEM_DB_URL)")
	return cmd
}
