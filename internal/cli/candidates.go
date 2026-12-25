package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/usecase/consolidate"
)

func newCandidatesCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "candidates",
		Short: "Review extracted candidates: list, approve and reject",
	}
	cmd.AddCommand(newCandidatesListCmd(), newCandidatesApproveCmd(), newCandidatesRejectCmd())
	return cmd
}

func openCandidateStore(ctx context.Context, cfg config.Config) (*postgres.Store, func(), error) {
	st, err := postgres.Open(ctx, cfg.DBURL)
	if err != nil {
		return nil, nil, err
	}
	return st, st.Close, nil
}

// resolveScope turns the flag values into the (tenant, user) pair a candidate is
// keyed by. Embedded mode has exactly one tenant and user, so it needs no flags.
func resolveScope(ctx context.Context, st *postgres.Store, tenant, user, userRef string) (domain.Scope, error) {
	// The CLI works on the database directly, so its operator may change shared
	// memory too.
	scope := domain.Scope{CanShare: true}
	if tenant == "" {
		scope.TenantID = auth.SeedTenantID
	} else {
		id, err := st.TenantBySlug(ctx, tenant)
		if err != nil {
			return domain.Scope{}, fmt.Errorf("resolve tenant %q: %w", tenant, err)
		}
		scope.TenantID = id
	}
	switch {
	case user != "":
		if !domain.IsUUID(user) {
			return domain.Scope{}, fmt.Errorf("--user %q is not a user id; name the user with --user-ref %s", user, user)
		}
		scope.UserID = user
	case userRef != "":
		id, err := st.UserByExternalRef(ctx, scope.TenantID, userRef)
		if err != nil {
			return domain.Scope{}, fmt.Errorf("resolve user %q: %w", userRef, err)
		}
		scope.UserID = id
	default:
		scope.UserID = auth.SeedUserID
	}
	return scope, nil
}

func newCandidatesListCmd() *cobra.Command {
	var (
		dbURL, tenant, user, userRef string
		status                       string
		limit                        int
		asJSON                       bool
	)
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List candidates in one status (default pending), newest first",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load(config.Overrides{DBURL: dbURL})
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			st, closeFn, err := openCandidateStore(ctx, cfg)
			if err != nil {
				return err
			}
			defer closeFn()
			scope, err := resolveScope(ctx, st, tenant, user, userRef)
			if err != nil {
				return err
			}
			rows, err := st.Candidates(ctx, scope, status, limit)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if asJSON {
				type row struct {
					ID             string   `json:"id"`
					Kind           string   `json:"kind"`
					Status         string   `json:"status"`
					Confidence     float64  `json:"confidence"`
					DedupeKey      string   `json:"dedupe_key"`
					Statement      string   `json:"statement"`
					SourceEventIDs []string `json:"source_event_ids"`
					PromptVersion  string   `json:"prompt_version"`
					Model          string   `json:"model"`
				}
				payload := make([]row, 0, len(rows))
				for _, c := range rows {
					payload = append(payload, row{
						ID: c.ID, Kind: c.Kind, Status: c.Status, Confidence: c.Confidence,
						DedupeKey: c.DedupeKey, Statement: consolidate.Statement(c),
						SourceEventIDs: c.SourceEventIDs, PromptVersion: c.PromptVersion, Model: c.Model,
					})
				}
				enc := json.NewEncoder(out)
				enc.SetIndent("", "  ")
				return enc.Encode(payload)
			}
			if len(rows) == 0 {
				fmt.Fprintf(out, "no candidates in status %q\n", cmpOrAll(status))
				return nil
			}
			for _, c := range rows {
				fmt.Fprintf(out, "%s  %-8s  %-9s  %.2f  %s\n", c.ID, c.Status, c.Kind, c.Confidence, consolidate.Statement(c))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&status, "status", "pending", "pending|accepted|rejected|merged (empty lists all)")
	cmd.Flags().IntVar(&limit, "limit", 50, "maximum rows")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	addScopeFlags(cmd, &dbURL, &tenant, &user, &userRef)
	return cmd
}

func newCandidatesApproveCmd() *cobra.Command {
	var (
		dbURL, tenant, user, userRef string
		asJSON                       bool
	)
	cmd := &cobra.Command{
		Use:   "approve <id> [id...]",
		Short: "Apply candidates as facts through the consolidation rules",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(config.Overrides{DBURL: dbURL})
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			st, closeFn, err := openCandidateStore(ctx, cfg)
			if err != nil {
				return err
			}
			defer closeFn()
			scope, err := resolveScope(ctx, st, tenant, user, userRef)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			for _, id := range args {
				c, err := st.CandidateByID(ctx, scope, id)
				if err != nil {
					return fmt.Errorf("read candidate %s: %w", id, err)
				}
				res, err := consolidate.Accept(ctx, st, scope, c)
				if err != nil {
					return fmt.Errorf("approve candidate %s: %w", id, err)
				}
				auditAction(ctx, st, scope, "candidate.approve", id, map[string]any{
					"kind": c.Kind, "outcome": res.Outcome, "fact_id": res.FactID,
				})
				if asJSON {
					if err := json.NewEncoder(out).Encode(res); err != nil {
						return err
					}
					continue
				}
				fmt.Fprintf(out, "%s  %s  fact=%s\n", res.CandidateID, res.Outcome, res.FactID)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	addScopeFlags(cmd, &dbURL, &tenant, &user, &userRef)
	return cmd
}

func newCandidatesRejectCmd() *cobra.Command {
	var (
		dbURL, tenant, user, userRef string
		reason                       string
	)
	cmd := &cobra.Command{
		Use:   "reject <id> [id...]",
		Short: "Close candidates without writing a fact, and record why",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(config.Overrides{DBURL: dbURL})
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			st, closeFn, err := openCandidateStore(ctx, cfg)
			if err != nil {
				return err
			}
			defer closeFn()
			scope, err := resolveScope(ctx, st, tenant, user, userRef)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			for _, id := range args {
				c, err := st.CandidateByID(ctx, scope, id)
				if err != nil {
					return fmt.Errorf("read candidate %s: %w", id, err)
				}
				if err := st.RejectCandidate(ctx, scope, id, reason); err != nil {
					return fmt.Errorf("reject candidate %s: %w", id, err)
				}
				auditAction(ctx, st, scope, "candidate.reject", id, map[string]any{
					"kind": c.Kind, "reason": reason,
				})
				fmt.Fprintf(out, "%s  rejected\n", id)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&reason, "reason", "", "why the candidate was rejected (recorded in the audit log)")
	addScopeFlags(cmd, &dbURL, &tenant, &user, &userRef)
	return cmd
}

func addScopeFlags(cmd *cobra.Command, dbURL, tenant, user, userRef *string) {
	cmd.Flags().StringVar(tenant, "tenant", "", "tenant slug (defaults to the seeded tenant)")
	cmd.Flags().StringVar(user, "user", "", "user id (defaults to the seeded user)")
	cmd.Flags().StringVar(userRef, "user-ref", "", "user external reference, resolved inside the tenant")
	cmd.Flags().StringVar(dbURL, "db-url", "", "PostgreSQL connection string")
}

// auditAction records a review decision. A failed audit write must not hide a
// completed decision, so it is reported to stderr and the command continues.
func auditAction(ctx context.Context, st *postgres.Store, scope domain.Scope, action, targetID string, detail map[string]any) {
	if err := st.InsertAudit(ctx, scope, action, "memory_candidate", targetID, detail); err != nil {
		fmt.Fprintf(os.Stderr, "warning: audit write failed for %s %s: %v\n", action, targetID, err)
	}
}

func cmpOrAll(status string) string {
	if strings.TrimSpace(status) == "" {
		return "all"
	}
	return status
}
