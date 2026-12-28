package cli

import (
	"fmt"
	"log/slog"
	"os"

	"github.com/spf13/cobra"

	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/platform/version"
)

// Execute runs the CLI and returns the process exit code.
func Execute() int {
	root := NewRoot()
	if err := root.Execute(); err != nil {
		if e, ok := err.(exitError); ok {
			return e.code
		}
		fmt.Fprintln(os.Stderr, "onemem:", err)
		return 1
	}
	return 0
}

// NewRoot builds the command tree. Commands are filled in phase by phase; a
// stub returns a clear error instead of pretending to work.
func NewRoot() *cobra.Command {
	var logLevel string
	root := &cobra.Command{
		Use:           "onemem",
		Short:         "Self-hosted external memory for any agent, framework or harness",
		SilenceUsage:  true,
		SilenceErrors: true,
		// The server always logs in the configured format. Other commands keep
		// plain warnings on a terminal unless a setting asks for more.
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Name() != "serve" && logLevel == "" && !config.LoggingRequested() {
				return nil
			}
			logger, err := config.Logger(os.Stderr, logLevel)
			if err != nil {
				return err
			}
			slog.SetDefault(logger)
			return nil
		},
	}
	root.PersistentFlags().StringVar(&logLevel, "log-level", "", "log level: debug, info, warn or error (default ONEMEM_LOG_LEVEL, then info)")

	root.AddCommand(
		newVersionCmd(),
		newServeCmd(),
		newMigrateCmd(),
		newDoctorCmd(),
		newPolicyCmd(),
		newStatsCmd(),
		newTenantCmd(),
		newUserCmd(),
		newTokenCmd(),
		newGroupCmd(),
		newAuditCmd(),
		newExportCmd(),
		newMCPCmd(),
		newEmbedCmd(),
		newVectorsCmd(),
		newExtractCmd(),
		newModelsCmd(),
		newCandidatesCmd(),
		newPurgeCmd(),
		newNoteCmd(),
		newDecisionCmd(),
		newProfileCmd(),
		newForgetCmd(),
		newSkillCmd(),
		newProcedureCmd(),
		newEpisodeCmd(),
	)
	return root
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print version information",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Printf("onemem %s (commit %s, built %s)\n", version.Version, version.Commit, version.BuildDate)
		},
	}
}
