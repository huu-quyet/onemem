package cli

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/spf13/cobra"

	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/usecase/memory"
)

// newPurgeCmd runs one short-retention purge pass. `serve --purge-interval`
// runs the same work on a schedule; this is for cron and for operators who
// keep the loop out of the server process.
func newPurgeCmd() *cobra.Command {
	var dbURL string
	var olderThan time.Duration
	var batch int
	cmd := &cobra.Command{
		Use:   "purge",
		Short: "Redact short-retention rows older than the window",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			cfg, err := config.Load(config.Overrides{DBURL: dbURL})
			if err != nil {
				return err
			}
			st, err := openPurgeStore(ctx, cfg)
			if err != nil {
				return err
			}
			defer st.Close()
			res, err := memory.PurgeOnce(ctx, memory.RetentionConfig{
				Store: st, OlderThan: olderThan, Batch: batch, Log: slog.Default(),
			})
			if err != nil {
				return err
			}
			fmt.Printf("purged facts=%d events=%d older_than=%s batch=%d\n",
				res.Facts, res.Events, olderThan, batch)
			return nil
		},
	}
	cmd.Flags().StringVar(&dbURL, "db-url", "", "PostgreSQL connection string")
	cmd.Flags().DurationVar(&olderThan, "older-than", 168*time.Hour, "purge rows older than this")
	cmd.Flags().IntVar(&batch, "batch", 1000, "rows redacted per tenant per pass")
	return cmd
}

func openPurgeStore(ctx context.Context, cfg config.Config) (*postgres.Store, error) {
	return postgres.Open(ctx, cfg.DBURL)
}
