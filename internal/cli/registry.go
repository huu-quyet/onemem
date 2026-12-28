package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/usecase/memory"
)

func newSkillCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "skill",
		Short: "Review and maintain the skill registry",
	}
	cmd.AddCommand(
		newSkillListCmd(),
		newSkillAddCmd(),
		newSkillPromoteCmd(),
		newSkillDeprecateCmd(),
	)
	return cmd
}

func newProcedureCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "procedure",
		Short: "Review and maintain the procedure registry",
	}
	cmd.AddCommand(
		newProcedureListCmd(),
		newProcedureAddCmd(),
		newProcedurePromoteCmd(),
		newProcedureDeprecateCmd(),
	)
	return cmd
}

func newEpisodeCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "episode",
		Short: "Read and rebuild the episode projection",
	}
	cmd.AddCommand(newEpisodeListCmd(), newEpisodeRebuildCmd())
	return cmd
}

// newRegistryStore opens the database the registry commands operate on. The
// registry lives beside candidates, so it reuses the same opener and scope
// resolution.
func newRegistryStore(ctx context.Context, cfg config.Config) (*postgres.Store, func(), error) {
	return openCandidateStore(ctx, cfg)
}

func newSkillListCmd() *cobra.Command {
	var (
		dbURL, tenant, user, userRef string
		name, status                 string
		limit                        int
		asJSON                       bool
	)
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List skill versions, newest first",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load(config.Overrides{DBURL: dbURL})
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			st, closeFn, err := newRegistryStore(ctx, cfg)
			if err != nil {
				return err
			}
			defer closeFn()
			scope, err := resolveScope(ctx, st, tenant, user, userRef)
			if err != nil {
				return err
			}
			rows, err := st.ListSkills(ctx, scope, domain.RegistryQuery{
				Name: name, Statuses: splitList(status), Limit: limit,
			})
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if asJSON {
				enc := json.NewEncoder(out)
				enc.SetIndent("", "  ")
				return enc.Encode(rows)
			}
			if len(rows) == 0 {
				fmt.Fprintln(out, "no skills")
				return nil
			}
			for _, s := range rows {
				fmt.Fprintf(out, "%s  %-10s  v%-3d  %-28s  %s\n", s.ID, s.Status, s.Version, s.Name, s.Description)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "filter by skill name")
	cmd.Flags().StringVar(&status, "status", "", "comma-separated statuses (empty lists all)")
	cmd.Flags().IntVar(&limit, "limit", 50, "maximum rows")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	addScopeFlags(cmd, &dbURL, &tenant, &user, &userRef)
	return cmd
}

func newSkillAddCmd() *cobra.Command {
	var (
		owner, ownerAgent, ownerGroup               string
		dbURL, tenant, user, userRef                string
		name, description, whenToUse, content, file string
		status                                      string
		tags, domains, agentIDs                     []string
		asJSON                                      bool
	)
	cmd := &cobra.Command{
		Use:   "add",
		Short: "Append a skill version owned by the calling user",
		Long: "Append a skill version. New versions start as draft or shadow: activation is a\n" +
			"separate, confirmed step, so nothing recorded here reaches an agent's context.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load(config.Overrides{DBURL: dbURL})
			if err != nil {
				return err
			}
			body := content
			if file != "" {
				if body != "" {
					return errors.New("pass either --content or --file, not both")
				}
				raw, err := os.ReadFile(file)
				if err != nil {
					return fmt.Errorf("read %s: %w", file, err)
				}
				body = string(raw)
			}
			if strings.TrimSpace(body) == "" {
				return errors.New("--content or --file is required")
			}
			ctx := cmd.Context()
			st, closeFn, err := newRegistryStore(ctx, cfg)
			if err != nil {
				return err
			}
			defer closeFn()
			scope, err := resolveScope(ctx, st, tenant, user, userRef)
			if err != nil {
				return err
			}
			rowOwner, err := domain.NewOwner(owner, ownerAgent, ownerGroup)
			if err != nil {
				return err
			}
			row, err := st.PutSkill(ctx, scope, domain.SkillInput{
				Owner:       rowOwner,
				Name:        name,
				Description: description,
				WhenToUse:   whenToUse,
				Content:     body,
				Tags:        tags,
				Domains:     domains,
				AgentIDs:    agentIDs,
				Status:      status,
			})
			if err != nil {
				return err
			}
			auditRegistry(ctx, st, scope, "skill.add", "skill", row.ID, map[string]any{
				"name": row.Name, "version": row.Version, "status": row.Status,
			})
			out := cmd.OutOrStdout()
			if asJSON {
				enc := json.NewEncoder(out)
				enc.SetIndent("", "  ")
				return enc.Encode(row)
			}
			fmt.Fprintf(out, "%s  v%d  %s  %s\n", row.ID, row.Version, row.Status, row.Name)
			return nil
		},
	}
	addOwnerFlags(cmd, &owner, &ownerAgent, &ownerGroup)
	cmd.Flags().StringVar(&name, "name", "", "skill name (required)")
	cmd.Flags().StringVar(&description, "description", "", "one line shown as context metadata (required)")
	cmd.Flags().StringVar(&whenToUse, "when-to-use", "", "when the host should load this skill (required)")
	cmd.Flags().StringVar(&content, "content", "", "skill body")
	cmd.Flags().StringVar(&file, "file", "", "read the skill body from this file")
	cmd.Flags().StringVar(&status, "status", domain.RegistryDraft, "draft|shadow")
	cmd.Flags().StringSliceVar(&tags, "tag", nil, "tag (repeatable)")
	cmd.Flags().StringSliceVar(&domains, "domain", nil, "domain (repeatable)")
	cmd.Flags().StringSliceVar(&agentIDs, "agent-id", nil, "agent id allowed to see this skill (repeatable; empty means every agent)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	addScopeFlags(cmd, &dbURL, &tenant, &user, &userRef)
	_ = cmd.MarkFlagRequired("name")
	_ = cmd.MarkFlagRequired("description")
	_ = cmd.MarkFlagRequired("when-to-use")
	return cmd
}

func newSkillPromoteCmd() *cobra.Command {
	var (
		dbURL, tenant, user, userRef string
		confirm                      bool
		asJSON                       bool
	)
	cmd := &cobra.Command{
		Use:   "promote <id>",
		Short: "Activate one skill version after explicit confirmation",
		Long: "Activate one draft or shadow skill version and retire the previously active\n" +
			"version of the same name. Promotion changes what every agent receives in its\n" +
			"context, so it refuses to run without --yes.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !confirm {
				return errors.New("promotion requires --yes: it retires the active version of the same name")
			}
			cfg, err := config.Load(config.Overrides{DBURL: dbURL})
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			st, closeFn, err := newRegistryStore(ctx, cfg)
			if err != nil {
				return err
			}
			defer closeFn()
			scope, err := resolveScope(ctx, st, tenant, user, userRef)
			if err != nil {
				return err
			}
			row, err := st.PromoteSkill(ctx, scope, args[0])
			if err != nil {
				return err
			}
			auditRegistry(ctx, st, scope, "skill.promote", "skill", row.ID, map[string]any{
				"name": row.Name, "version": row.Version,
			})
			return printSkill(cmd, row, asJSON)
		},
	}
	cmd.Flags().BoolVar(&confirm, "yes", false, "confirm the promotion")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	addScopeFlags(cmd, &dbURL, &tenant, &user, &userRef)
	return cmd
}

func newSkillDeprecateCmd() *cobra.Command {
	var (
		dbURL, tenant, user, userRef string
		asJSON                       bool
	)
	cmd := &cobra.Command{
		Use:   "deprecate <id>",
		Short: "Retire one skill version",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(config.Overrides{DBURL: dbURL})
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			st, closeFn, err := newRegistryStore(ctx, cfg)
			if err != nil {
				return err
			}
			defer closeFn()
			scope, err := resolveScope(ctx, st, tenant, user, userRef)
			if err != nil {
				return err
			}
			row, err := st.DeprecateSkill(ctx, scope, args[0])
			if err != nil {
				return err
			}
			auditRegistry(ctx, st, scope, "skill.deprecate", "skill", row.ID, map[string]any{
				"name": row.Name, "version": row.Version,
			})
			return printSkill(cmd, row, asJSON)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	addScopeFlags(cmd, &dbURL, &tenant, &user, &userRef)
	return cmd
}

func addOwnerFlags(cmd *cobra.Command, owner, agent, group *string) {
	cmd.Flags().StringVar(owner, "owner", domain.OwnerUser, "whose memory this is: user|group|agent|tenant")
	cmd.Flags().StringVar(agent, "owner-agent", "", "agent that owns it, with --owner agent")
	cmd.Flags().StringVar(group, "owner-group", "", "group that owns it, with --owner group; the user has to be a member (onemem group add-member)")
}

func printSkill(cmd *cobra.Command, row domain.Skill, asJSON bool) error {
	out := cmd.OutOrStdout()
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(row)
	}
	fmt.Fprintf(out, "%s  v%d  %s  %s\n", row.ID, row.Version, row.Status, row.Name)
	return nil
}

func newProcedureListCmd() *cobra.Command {
	var (
		dbURL, tenant, user, userRef string
		name, status                 string
		limit                        int
		asJSON                       bool
	)
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List procedure versions, newest first",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load(config.Overrides{DBURL: dbURL})
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			st, closeFn, err := newRegistryStore(ctx, cfg)
			if err != nil {
				return err
			}
			defer closeFn()
			scope, err := resolveScope(ctx, st, tenant, user, userRef)
			if err != nil {
				return err
			}
			rows, err := st.ListProcedures(ctx, scope, domain.RegistryQuery{
				Name: name, Statuses: splitList(status), Limit: limit,
			})
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if asJSON {
				enc := json.NewEncoder(out)
				enc.SetIndent("", "  ")
				return enc.Encode(rows)
			}
			if len(rows) == 0 {
				fmt.Fprintln(out, "no procedures")
				return nil
			}
			for _, p := range rows {
				fmt.Fprintf(out, "%s  %-10s  v%-3d  %-28s  runs=%d rate=%.2f\n",
					p.ID, p.Status, p.Version, p.Name, p.ShadowRuns, p.ShadowSuccessRate)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "filter by procedure name")
	cmd.Flags().StringVar(&status, "status", "", "comma-separated statuses (empty lists all)")
	cmd.Flags().IntVar(&limit, "limit", 50, "maximum rows")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	addScopeFlags(cmd, &dbURL, &tenant, &user, &userRef)
	return cmd
}

func newProcedureAddCmd() *cobra.Command {
	var (
		owner, ownerAgent, ownerGroup  string
		dbURL, tenant, user, userRef   string
		name, goal, status             string
		steps, guards, branches        []string
		preconditions, successCriteria []string
		domains, agents                []string
		asJSON                         bool
	)
	cmd := &cobra.Command{
		Use:   "add",
		Short: "Append a procedure version owned by the calling user",
		Long: "Append a procedure version. New versions start as draft or shadow; activation\n" +
			"needs measured runs, the configured threshold, and an explicit --yes.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load(config.Overrides{DBURL: dbURL})
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			st, closeFn, err := newRegistryStore(ctx, cfg)
			if err != nil {
				return err
			}
			defer closeFn()
			scope, err := resolveScope(ctx, st, tenant, user, userRef)
			if err != nil {
				return err
			}
			rowOwner, err := domain.NewOwner(owner, ownerAgent, ownerGroup)
			if err != nil {
				return err
			}
			row, err := st.PutProcedure(ctx, scope, domain.ProcedureInput{
				Owner:           rowOwner,
				Name:            name,
				Goal:            goal,
				Steps:           steps,
				Preconditions:   preconditions,
				SuccessCriteria: successCriteria,
				Guards:          guards,
				Branches:        branches,
				Domains:         domains,
				Agents:          agents,
				Status:          status,
			})
			if err != nil {
				return err
			}
			auditRegistry(ctx, st, scope, "procedure.add", "procedure", row.ID, map[string]any{
				"name": row.Name, "version": row.Version, "status": row.Status,
			})
			out := cmd.OutOrStdout()
			if asJSON {
				enc := json.NewEncoder(out)
				enc.SetIndent("", "  ")
				return enc.Encode(row)
			}
			fmt.Fprintf(out, "%s  v%d  %s  %s\n", row.ID, row.Version, row.Status, row.Name)
			return nil
		},
	}
	addOwnerFlags(cmd, &owner, &ownerAgent, &ownerGroup)
	cmd.Flags().StringVar(&name, "name", "", "procedure name (required)")
	cmd.Flags().StringVar(&goal, "goal", "", "what running the procedure achieves (required)")
	cmd.Flags().StringArrayVar(&steps, "step", nil, "ordered step (repeatable, required)")
	cmd.Flags().StringArrayVar(&guards, "guard", nil, "guard that must never be cut (repeatable)")
	cmd.Flags().StringArrayVar(&branches, "branch", nil, "conditional branch, cut before the guards (repeatable)")
	cmd.Flags().StringArrayVar(&preconditions, "precondition", nil, "precondition (repeatable)")
	cmd.Flags().StringArrayVar(&successCriteria, "success-criterion", nil, "success criterion (repeatable)")
	cmd.Flags().StringSliceVar(&domains, "domain", nil, "domain (repeatable)")
	cmd.Flags().StringSliceVar(&agents, "agent-id", nil, "agent id this procedure belongs to (repeatable)")
	cmd.Flags().StringVar(&status, "status", domain.RegistryDraft, "draft|shadow")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	addScopeFlags(cmd, &dbURL, &tenant, &user, &userRef)
	_ = cmd.MarkFlagRequired("name")
	_ = cmd.MarkFlagRequired("goal")
	return cmd
}

func newProcedurePromoteCmd() *cobra.Command {
	var (
		dbURL, tenant, user, userRef string
		confirm                      bool
		asJSON                       bool
	)
	cmd := &cobra.Command{
		Use:   "promote <id>",
		Short: "Activate one procedure version once its shadow evidence clears the gate",
		Long: "Activate one procedure version. It must have at least\n" +
			"registry.promote_min_runs finished runs at registry.promote_min_rate success.\n" +
			"One shared with others also needs success from registry.promote_min_users users.\n" +
			"Only a shadow version can run, so a draft passes only when the gate is zero.\n" +
			"Promotion changes what every agent runs, so it refuses to run without --yes.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !confirm {
				return errors.New("promotion requires --yes: it retires the active version of the same name")
			}
			cfg, err := config.Load(config.Overrides{DBURL: dbURL})
			if err != nil {
				return err
			}
			pol, _, err := policy.Load(cfg.PolicyFile)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			st, closeFn, err := newRegistryStore(ctx, cfg)
			if err != nil {
				return err
			}
			defer closeFn()
			scope, err := resolveScope(ctx, st, tenant, user, userRef)
			if err != nil {
				return err
			}
			row, err := st.PromoteProcedure(ctx, scope, args[0], pol.PromoteGate())
			if err != nil {
				return err
			}
			auditRegistry(ctx, st, scope, "procedure.promote", "procedure", row.ID, map[string]any{
				"name": row.Name, "version": row.Version,
				"runs": row.ShadowRuns, "rate": row.ShadowSuccessRate,
			})
			return printProcedure(cmd, row, asJSON)
		},
	}
	cmd.Flags().BoolVar(&confirm, "yes", false, "confirm the promotion")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	addScopeFlags(cmd, &dbURL, &tenant, &user, &userRef)
	return cmd
}

func newProcedureDeprecateCmd() *cobra.Command {
	var (
		dbURL, tenant, user, userRef string
		asJSON                       bool
	)
	cmd := &cobra.Command{
		Use:   "deprecate <id>",
		Short: "Retire one procedure version",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(config.Overrides{DBURL: dbURL})
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			st, closeFn, err := newRegistryStore(ctx, cfg)
			if err != nil {
				return err
			}
			defer closeFn()
			scope, err := resolveScope(ctx, st, tenant, user, userRef)
			if err != nil {
				return err
			}
			row, err := st.DeprecateProcedure(ctx, scope, args[0])
			if err != nil {
				return err
			}
			auditRegistry(ctx, st, scope, "procedure.deprecate", "procedure", row.ID, map[string]any{
				"name": row.Name, "version": row.Version,
			})
			return printProcedure(cmd, row, asJSON)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	addScopeFlags(cmd, &dbURL, &tenant, &user, &userRef)
	return cmd
}

func printProcedure(cmd *cobra.Command, row domain.Procedure, asJSON bool) error {
	out := cmd.OutOrStdout()
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(row)
	}
	fmt.Fprintf(out, "%s  v%d  %s  %s  runs=%d rate=%.2f\n",
		row.ID, row.Version, row.Status, row.Name, row.ShadowRuns, row.ShadowSuccessRate)
	return nil
}

func newEpisodeListCmd() *cobra.Command {
	var (
		dbURL, tenant, user, userRef string
		sessionID                    string
		limit                        int
		asJSON                       bool
	)
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List task windows, newest first",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load(config.Overrides{DBURL: dbURL})
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			st, closeFn, err := newRegistryStore(ctx, cfg)
			if err != nil {
				return err
			}
			defer closeFn()
			scope, err := resolveScope(ctx, st, tenant, user, userRef)
			if err != nil {
				return err
			}
			rows, err := st.ListEpisodes(ctx, scope, domain.EpisodeQuery{SessionID: sessionID, Limit: limit})
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if asJSON {
				enc := json.NewEncoder(out)
				enc.SetIndent("", "  ")
				return enc.Encode(rows)
			}
			if len(rows) == 0 {
				fmt.Fprintln(out, "no episodes")
				return nil
			}
			for _, e := range rows {
				fmt.Fprintf(out, "%s  %s..%s  %-40s  %s\n",
					e.ID, e.StartedAt.Format("2006-01-02T15:04:05Z07:00"),
					e.EndedAt.Format("15:04:05Z07:00"), oneLineText(e.Goal, 40), e.Outcome)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&sessionID, "session", "", "only the windows of this session")
	cmd.Flags().IntVar(&limit, "limit", 50, "maximum rows")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	addScopeFlags(cmd, &dbURL, &tenant, &user, &userRef)
	return cmd
}

func newEpisodeRebuildCmd() *cobra.Command {
	var (
		dbURL, tenant, user, userRef string
		sessionID                    string
		all                          bool
	)
	cmd := &cobra.Command{
		Use:   "rebuild",
		Short: "Rebuild task windows from the journal",
		Long: "Project a session's events into task windows and replace the stored rows.\n" +
			"The journal is the source of truth, so running the rebuild twice produces the\n" +
			"same rows instead of appending a second copy.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if (sessionID == "") != all {
				return errors.New("pass exactly one of --session or --all")
			}
			cfg, err := config.Load(config.Overrides{DBURL: dbURL})
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			st, closeFn, err := newRegistryStore(ctx, cfg)
			if err != nil {
				return err
			}
			defer closeFn()
			scope, err := resolveScope(ctx, st, tenant, user, userRef)
			if err != nil {
				return err
			}
			sessions := []string{sessionID}
			if all {
				rows, err := st.ListSessions(ctx, scope)
				if err != nil {
					return err
				}
				sessions = sessions[:0]
				for _, s := range rows {
					sessions = append(sessions, s.ID)
				}
			}
			out := cmd.OutOrStdout()
			total := 0
			for _, id := range sessions {
				n, err := memory.RebuildEpisodes(ctx, st, scope, id)
				if err != nil {
					return fmt.Errorf("rebuild session %s: %w", id, err)
				}
				total += n
				fmt.Fprintf(out, "%s  %d episodes\n", id, n)
			}
			fmt.Fprintf(out, "total %d episodes\n", total)
			return nil
		},
	}
	cmd.Flags().StringVar(&sessionID, "session", "", "rebuild one session")
	cmd.Flags().BoolVar(&all, "all", false, "rebuild every session of the scope")
	addScopeFlags(cmd, &dbURL, &tenant, &user, &userRef)
	return cmd
}

// oneLineText flattens text into one bounded line for terminal output.
func oneLineText(s string, limit int) string {
	line := strings.Join(strings.Fields(s), " ")
	r := []rune(line)
	if len(r) > limit {
		return string(r[:limit]) + "…"
	}
	return line
}

// splitList turns a comma-separated flag value into the slice the store expects.
func splitList(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// auditRegistry records a registry transition. A failed audit write must not
// hide a completed change, so it is reported to stderr and the command goes on.
func auditRegistry(ctx context.Context, st *postgres.Store, scope domain.Scope, action, targetType, targetID string, detail map[string]any) {
	if err := st.InsertAudit(ctx, scope, action, targetType, targetID, detail); err != nil {
		fmt.Fprintf(os.Stderr, "warning: audit write failed for %s %s: %v\n", action, targetID, err)
	}
}
