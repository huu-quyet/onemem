package cli

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"time"

	"github.com/spf13/cobra"

	"github.com/huu-quyet/onemem/internal/adapter/modelclient"
	"github.com/huu-quyet/onemem/internal/platform/config"
)

func newModelsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "models",
		Short: "Inspect and probe the configured model endpoints",
		Args:  cobra.NoArgs,
	}
	cmd.AddCommand(newModelsCheckCmd())
	return cmd
}

func newModelsCheckCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "check",
		Short: "Print the effective model configuration and probe each endpoint",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			models, err := config.LoadModels()
			if err != nil {
				return err
			}
			failed := false
			for _, row := range []struct {
				name     string
				endpoint config.ModelEndpoint
				probe    func(context.Context, config.ModelEndpoint) (string, error)
			}{
				{"llm", models.LLM, probeChat},
				{"embedding", models.Embedding, probeEmbedding},
				{"rerank", models.Rerank, probeRerank},
			} {
				e := row.endpoint
				if !e.Configured() {
					fmt.Printf("%-9s not configured\n", row.name)
					continue
				}
				fmt.Printf("%-9s base_url=%s model=%s key=%s timeout=%s\n",
					row.name, e.BaseURL, e.Model, modelclient.MaskSecret(e.APIKey), timeoutLabel(e.Timeout))
				if !loopback(e.BaseURL) {
					fmt.Printf("          warning: %s is not loopback; content leaves this machine\n", e.BaseURL)
				}
				ctx, cancel := context.WithTimeout(cmd.Context(), 5*time.Second)
				detail, err := row.probe(ctx, e)
				cancel()
				if err != nil {
					fmt.Printf("          probe failed: %v\n", err)
					failed = true
					continue
				}
				fmt.Printf("          probe ok (%s)\n", detail)
			}
			if failed {
				return fmt.Errorf("one or more model endpoints failed their probe")
			}
			return nil
		},
	}
	return cmd
}

// Each probe calls the route its capability uses: a chat-only or rerank-only
// server would fail a probe of /embeddings.

func probeChat(ctx context.Context, e config.ModelEndpoint) (string, error) {
	client, err := modelclient.NewChat(e)
	if err != nil {
		return "", err
	}
	return "chat", client.Probe(ctx)
}

func probeEmbedding(ctx context.Context, e config.ModelEndpoint) (string, error) {
	client, err := modelclient.NewEmbedder(e)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("embed dim=%d", client.Dim()), client.Probe(ctx)
}

func probeRerank(ctx context.Context, e config.ModelEndpoint) (string, error) {
	scores, err := modelclient.NewReranker(e).Rerank(ctx, "ping", []string{"pong"})
	if err == nil && len(scores) != 1 {
		err = fmt.Errorf("rerank returned %d scores for 1 document", len(scores))
	}
	return "rerank", err
}

func timeoutLabel(d time.Duration) string {
	if d <= 0 {
		return "default"
	}
	return d.String()
}

// loopback reports whether a base URL stays on this machine.
func loopback(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return false
	}
	if u.Hostname() == "localhost" {
		return true
	}
	ip := net.ParseIP(u.Hostname())
	return ip != nil && ip.IsLoopback()
}
