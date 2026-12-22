package cli

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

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
	}
	root.PersistentFlags().StringVar(&logLevel, "log-level", "info", "log level (debug|info|warn|error)")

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
		newAuditCmd(),
		newExportCmd(),
		newMCPCmd(),
		newEmbedCmd(),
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
