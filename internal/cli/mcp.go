package cli

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/huu-quyet/onemem/internal/adapter/mcp"
	"github.com/huu-quyet/onemem/internal/platform/version"
	"github.com/huu-quyet/onemem/pkg/onemem"
)

// newMCPCmd serves the Model Context Protocol tools over stdio. Hosts launch
// this as a child process; it prints protocol frames on stdout, so nothing else
// may write there.
func newMCPCmd() *cobra.Command {
	var (
		hubURL   string
		token    string
		tenantID string
		userID   string
		agentID  string
	)
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Serve memory tools over the Model Context Protocol (stdio)",
		Long: "Serve the retain, recall, note, decide and forget tools on stdin/stdout.\n" +
			"A server that is already running offers the same tools at /mcp, where the\n" +
			"token alone says who the user is.\n\n" +
			"The tenant and user are not discoverable from the token, so pass them with\n" +
			"--tenant-id and --user-id or set ONEMEM_TENANT_ID and ONEMEM_USER_ID.\n" +
			"The token needs memory.read, memory.write, and memory.curate for note and\n" +
			"decide to be accepted.",
		Args:          cobra.NoArgs,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if tenantID == "" || userID == "" {
				return fmt.Errorf("tenant and user are required: pass --tenant-id/--user-id or set ONEMEM_TENANT_ID/ONEMEM_USER_ID")
			}
			client, err := onemem.NewClient(hubURL, token)
			if err != nil {
				return err
			}
			defer client.Close()

			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()

			srv := mcp.New(mcp.Options{
				Backend:  client,
				TenantID: tenantID,
				UserID:   userID,
				AgentID:  agentID,
				Version:  version.Version,
			})
			return srv.Run(ctx)
		},
	}
	cmd.Flags().StringVar(&hubURL, "hub-url", envDefault("ONEMEM_URL", "http://127.0.0.1:8080"), "hub base URL")
	cmd.Flags().StringVar(&token, "token", os.Getenv("ONEMEM_TOKEN"), "API token (default $ONEMEM_TOKEN); leave empty only when the hub does not require auth")
	cmd.Flags().StringVar(&tenantID, "tenant-id", os.Getenv("ONEMEM_TENANT_ID"), "tenant the token belongs to")
	cmd.Flags().StringVar(&userID, "user-id", os.Getenv("ONEMEM_USER_ID"), "user the token belongs to")
	cmd.Flags().StringVar(&agentID, "agent-id", envDefault("ONEMEM_AGENT_ID", "mcp-client"), "agent id recorded on notes and decisions")
	return cmd
}

// envDefault returns the value of key, or fallback when it is empty.
func envDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
