package cli

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/huu-quyet/onemem/internal/adapter/modelclient"
	"github.com/huu-quyet/onemem/internal/app"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/usecase/consolidate"
	"github.com/huu-quyet/onemem/internal/usecase/extract"
)

func newExtractCmd() *cobra.Command {
	var (
		dbURL   string
		tenant  string
		user    string
		userRef string
		session string
		enqueue bool
		asJSON  bool
	)
	cmd := &cobra.Command{
		Use:   "extract",
		Short: "Extract memory candidates from the newest window of a session",
		Long: `Run the extraction pipeline over the newest window of one session and report
what it produced: tier 1 regex, tier 2 near-duplicate suppression, tier 3
novelty, then tier 4 when a chat model profile is configured.

Without a chat profile only the heuristic tiers run. A spent daily budget
degrades to those tiers and reports model_budget_exhausted rather than failing,
so ingestion is never blocked.

--enqueue only records the job for a running worker instead of extracting now.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if session == "" {
				return errors.New("--session is required")
			}
			cfg, err := config.Load(config.Overrides{DBURL: dbURL})
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			st, closeStore, err := openCandidateStore(ctx, cfg)
			if err != nil {
				return err
			}
			defer closeStore()
			scope, err := resolveScope(ctx, st, tenant, user, userRef)
			if err != nil {
				return err
			}
			pol, _, err := policy.Load(cfg.PolicyFile)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if enqueue {
				id, err := st.EnqueueJob(ctx, scope, domain.JobInput{
					Kind:      "extract",
					Trigger:   "manual",
					SessionID: session,
				})
				if err != nil {
					return err
				}
				fmt.Fprintf(out, "queued %s\n", id)
				return nil
			}
			ex, err := newExtractor(pol)
			if err != nil {
				return err
			}
			worker := consolidate.New(st, ex, consolidate.Config{
				Owner: "cli",
				Rules: app.ExtractRules(pol),
			})
			// No window bounds: the worker extracts the newest window of the
			// session, which is what an operator asking by hand wants.
			stats, err := worker.Extract(ctx, scope, domain.Job{Trigger: "manual", SessionID: session})
			if err != nil {
				return err
			}
			if asJSON {
				enc := json.NewEncoder(out)
				enc.SetIndent("", "  ")
				return enc.Encode(stats)
			}
			fmt.Fprintf(out, "turns %d  candidates %d  created %d  accepted %d  held %d  rejected %d\n",
				stats.Turns, stats.Candidates, stats.Created, stats.Accepted, stats.Held, stats.Rejected)
			fmt.Fprintf(out, "tiers %v\n", stats.Tiers)
			if len(stats.Degraded) > 0 {
				fmt.Fprintf(out, "degraded %v\n", stats.Degraded)
			}
			fmt.Fprintf(out, "model %s  prompt_version %s\n", ex.Model(), ex.PromptVersion())
			return nil
		},
	}
	addScopeFlags(cmd, &dbURL, &tenant, &user, &userRef)
	cmd.Flags().StringVar(&session, "session", "", "session id to extract from")
	cmd.Flags().BoolVar(&enqueue, "enqueue", false, "queue the job for a running worker instead of extracting now")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the stats as JSON")
	return cmd
}

// newExtractor builds the extractor the commands share. The chat model is
// optional: without one the extractor stops after the heuristic tiers.
func newExtractor(pol policy.Policy) (*extract.Extractor, error) {
	models, err := config.LoadModels()
	if err != nil {
		return nil, err
	}
	var chatter llm.Chatter
	if models.LLM.Configured() {
		client, err := modelclient.NewChat(models.LLM)
		if err != nil {
			return nil, err
		}
		chatter = client
	}
	loc, err := config.Timezone()
	if err != nil {
		return nil, err
	}
	return app.NewExtractor(pol, chatter, nil, loc), nil
}
