package cli

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/huu-quyet/onemem/internal/adapter/stats"
	"github.com/huu-quyet/onemem/internal/platform/config"
)

func newStatsCmd() *cobra.Command {
	var (
		tenant  string
		jsonOut bool
	)
	cmd := &cobra.Command{
		Use:   "stats",
		Short: "Print counters and backlog for the hub (reads the database directly)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if os.Getenv("ONEMEM_AUTH_MODE") == "" {
				_ = os.Setenv("ONEMEM_AUTH_MODE", "embedded")
			}
			cfg, err := config.Load(config.Overrides{})
			if err != nil {
				return err
			}
			s, err := stats.Postgres(cmd.Context(), cfg.DBURL, tenant)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if jsonOut {
				b, err := json.MarshalIndent(s, "", "  ")
				if err != nil {
					return err
				}
				fmt.Fprintln(out, string(b))
				return nil
			}
			fmt.Fprint(out, formatStats(s, cfg.CacheDriver))
			return nil
		},
	}
	cmd.Flags().StringVar(&tenant, "tenant", "", "tenant slug (required in PostgreSQL modes)")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "print JSON")
	return cmd
}

// formatStats renders the layout shown in docs/operations.md. Cache hit ratio is a runtime
// figure the CLI cannot see, so only the configured driver is shown.
func formatStats(s stats.Stats, cacheDriver string) string {
	oldest := "none"
	if s.OldestUnprocessedEvent != nil {
		oldest = s.OldestUnprocessedEvent.UTC().Format("2006-01-02T15:04:05Z")
	}
	return fmt.Sprintf("sessions: %d   events: %d   facts: %d   candidates: %d\n"+
		"oldest_unprocessed_event: %s\n"+
		"extract_backlog: %d   consolidation_backlog: %d\n"+
		"db_size: %.1f MB   cache: %s\n",
		s.Sessions, s.Events, s.Facts, s.Candidates, oldest,
		s.ExtractBacklog, s.ConsolidationBacklog,
		float64(s.DBSizeBytes)/(1<<20), cacheDriver)
}
