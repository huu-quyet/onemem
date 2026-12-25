package cli

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/huu-quyet/onemem/internal/adapter/doctor"
	"github.com/huu-quyet/onemem/internal/platform/config"
)

func newDoctorCmd() *cobra.Command {
	var (
		jsonOut bool
		cfgPath string
	)
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Check database, schema, auth and cache configuration",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if os.Getenv("ONEMEM_AUTH_MODE") == "" {
				_ = os.Setenv("ONEMEM_AUTH_MODE", "embedded")
			}
			cfg, err := config.Load(config.Overrides{PolicyFile: cfgPath})
			if err != nil {
				return err
			}
			// ONEMEM_READONLY_DB_URL, when set, carries the catalog probes so the
			// serving DSN in ONEMEM_DB_URL is only inspected, never used to read.
			report := doctor.RunWithOptions(cmd.Context(), cfg, doctor.Options{
				ReadonlyDBURL: os.Getenv("ONEMEM_READONLY_DB_URL"),
			})
			out := cmd.OutOrStdout()
			if jsonOut {
				b, err := report.JSON()
				if err != nil {
					return err
				}
				fmt.Fprintln(out, string(b))
			} else {
				for _, c := range report.Checks {
					detail := c.Detail
					if detail != "" {
						detail = " — " + detail
					}
					fmt.Fprintf(out, "[%-4s] %-12s%s\n", c.Status, c.Name, detail)
				}
				fmt.Fprintf(out, "status: %s\n", report.Status)
			}
			code := report.ExitCode()
			if code != 0 {
				return exitError{code: code}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&jsonOut, "json", false, "print JSON report")
	cmd.Flags().StringVar(&cfgPath, "config", "", "path to onemem.json")
	return cmd
}

// exitError carries a specific process exit code without printing an error.
type exitError struct{ code int }

func (e exitError) Error() string { return fmt.Sprintf("exit %d", e.code) }
