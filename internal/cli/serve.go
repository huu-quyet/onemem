package cli

import (
	"fmt"
	"log/slog"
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
			setupLogging(cfg.LogLevel)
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
			return app.Serve(ctx, app.Options{
				Config: cfg, Models: models, Policy: pol, PolicyVersion: version,
				PurgeInterval: purgeInterval, RetentionWindow: retentionWindow,
			})
		},
	}
	cmd.Flags().StringVar(&listen, "listen", "", "listen address (overrides ONEMEM_LISTEN_ADDR)")
	cmd.Flags().StringVar(&dbURL, "db-url", "", "PostgreSQL connection string")
	cmd.Flags().StringVar(&policyFile, "policy", "", "path to onemem.json")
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
			if dbURL == "" {
				dbURL = os.Getenv("ONEMEM_DB_URL")
			}
			if dbURL == "" {
				return fmt.Errorf("--db-url or ONEMEM_DB_URL is required")
			}
			res, err := migrate.RunPostgres(ctx, dbURL)
			if err != nil {
				return err
			}
			fmt.Printf("applied %v\n", res.Applied)
			return nil
		},
	}
	cmd.Flags().StringVar(&dbURL, "db-url", "", "PostgreSQL connection string")
	return cmd
}

func setupLogging(level string) {
	var lv slog.Level
	switch level {
	case "debug":
		lv = slog.LevelDebug
	case "warn":
		lv = slog.LevelWarn
	case "error":
		lv = slog.LevelError
	default:
		lv = slog.LevelInfo
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: lv})))
}
