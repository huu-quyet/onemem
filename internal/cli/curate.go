package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/platform/version"
	"github.com/huu-quyet/onemem/internal/usecase/memory"
)

// curateFlags are shared by the commands that write a curated memory row.
type curateFlags struct {
	dbURL, tenant, user, userRef   string
	agent, session, scopeKey, text string
	tags                           []string
}

func (f *curateFlags) bind(cmd *cobra.Command) {
	addScopeFlags(cmd, &f.dbURL, &f.tenant, &f.user, &f.userRef)
	cmd.Flags().StringVar(&f.agent, "agent", "cli", "agent id that owns the memory")
	cmd.Flags().StringVar(&f.session, "session", "", "existing session id (a new cli session is created when empty)")
	cmd.Flags().StringVar(&f.scopeKey, "scope-key", "", "project scope key (prj_ plus 16 lowercase hex characters)")
}

func newNoteCmd() *cobra.Command {
	var flags curateFlags
	cmd := &cobra.Command{
		Use:   "note",
		Short: "Write a curated note to memory",
		Long: "Write a note event. The hub projects it into memory_facts; notes are\n" +
			"curated memory, so this command talks to the database directly.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(flags.text) == "" {
				return fmt.Errorf("--text is required")
			}
			cfg, err := config.Load(config.Overrides{DBURL: flags.dbURL})
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			st, closeFn, err := openCandidateStore(ctx, cfg)
			if err != nil {
				return err
			}
			defer closeFn()
			scope, err := resolveScope(ctx, st, flags.tenant, flags.user, flags.userRef)
			if err != nil {
				return err
			}
			ev := newCuratedEvent(flags, scope, event.KindNote)
			ev.Content = &flags.text
			ev.Note = &event.Note{Tags: flags.tags}
			id, err := appendCurated(ctx, st, scope, ev)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s\n", id)
			return nil
		},
	}
	cmd.Flags().StringVar(&flags.text, "text", "", "note text (required)")
	cmd.Flags().StringSliceVar(&flags.tags, "tag", nil, "tag (repeatable)")
	flags.bind(cmd)
	return cmd
}

func newDecisionCmd() *cobra.Command {
	var (
		flags        curateFlags
		status       string
		rationale    string
		alternatives []string
		topic        string
		supersedes   string
	)
	cmd := &cobra.Command{
		Use:   "decision",
		Short: "Record a decision",
		Long: "Record a decision. The confirming user is filled from the resolved\n" +
			"identity; there is no flag to nominate someone else.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(flags.text) == "" {
				return fmt.Errorf("--text is required")
			}
			switch status {
			case "proposed", "accepted", "rejected", "superseded":
			default:
				return fmt.Errorf("--status must be proposed, accepted, rejected, or superseded")
			}
			cfg, err := config.Load(config.Overrides{DBURL: flags.dbURL})
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			st, closeFn, err := openCandidateStore(ctx, cfg)
			if err != nil {
				return err
			}
			defer closeFn()
			scope, err := resolveScope(ctx, st, flags.tenant, flags.user, flags.userRef)
			if err != nil {
				return err
			}
			ev := newCuratedEvent(flags, scope, event.KindDecision)
			ev.Content = &flags.text
			ev.Decision = &event.Decision{
				Status: status, Rationale: rationale, Alternatives: alternatives,
				Scope: topic, SupersedesEventID: supersedes,
			}
			if ev.Extra == nil {
				ev.Extra = map[string]json.RawMessage{}
			}
			// The CLI writes with the resolved user's authority, exactly as the
			// HTTP handler fills confirmed_by from the credential.
			confirmed, err := json.Marshal(scope.UserID)
			if err != nil {
				return err
			}
			ev.Extra["x-exp.confirmed_by"] = confirmed
			id, err := appendCurated(ctx, st, scope, ev)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s\n", id)
			return nil
		},
	}
	cmd.Flags().StringVar(&flags.text, "text", "", "decision statement (required)")
	cmd.Flags().StringVar(&status, "status", "proposed", "proposed|accepted|rejected|superseded")
	cmd.Flags().StringVar(&rationale, "rationale", "", "why the decision was taken")
	cmd.Flags().StringSliceVar(&alternatives, "alternative", nil, "alternative considered (repeatable)")
	cmd.Flags().StringVar(&topic, "topic", "", "decision topic, e.g. storage")
	cmd.Flags().StringVar(&supersedes, "supersedes", "", "event id of the decision this one replaces")
	flags.bind(cmd)
	return cmd
}

func newProfileCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "profile",
		Short: "Read and write the active profile",
	}
	cmd.AddCommand(newProfileShowCmd(), newProfileSetCmd())
	return cmd
}

func newProfileShowCmd() *cobra.Command {
	var flags curateFlags
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "show",
		Short: "Print the active profile",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load(config.Overrides{DBURL: flags.dbURL})
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			st, closeFn, err := openCandidateStore(ctx, cfg)
			if err != nil {
				return err
			}
			defer closeFn()
			scope, err := resolveScope(ctx, st, flags.tenant, flags.user, flags.userRef)
			if err != nil {
				return err
			}
			scope.AgentID = flags.agent
			profile, found, err := st.ActiveProfile(ctx, scope)
			if err != nil {
				return err
			}
			if !found {
				return fmt.Errorf("no active profile for agent %q", flags.agent)
			}
			out := cmd.OutOrStdout()
			if asJSON {
				enc := json.NewEncoder(out)
				enc.SetIndent("", "  ")
				return enc.Encode(map[string]any{
					"id": profile.ID, "version": profile.Version,
					"content": json.RawMessage(profile.Content), "rendered": profile.Rendered,
					"token_count": profile.TokenCount, "source_event_ids": profile.SourceEventIDs,
					"updated_at": profile.UpdatedAt,
				})
			}
			fmt.Fprint(out, profile.Rendered)
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	flags.bind(cmd)
	return cmd
}

func newProfileSetCmd() *cobra.Command {
	var (
		flags  curateFlags
		file   string
		source []string
	)
	cmd := &cobra.Command{
		Use:   "set",
		Short: "Write a new active profile version from a JSON document",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if file == "" {
				return fmt.Errorf("--file is required")
			}
			raw, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			content := strings.TrimSpace(string(raw))
			if !strings.HasPrefix(content, "{") || !json.Valid([]byte(content)) {
				return fmt.Errorf("%s must contain a JSON object", file)
			}
			cfg, err := config.Load(config.Overrides{DBURL: flags.dbURL})
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			st, closeFn, err := openCandidateStore(ctx, cfg)
			if err != nil {
				return err
			}
			defer closeFn()
			scope, err := resolveScope(ctx, st, flags.tenant, flags.user, flags.userRef)
			if err != nil {
				return err
			}
			scope.AgentID = flags.agent
			profile, err := st.PutProfile(ctx, scope, domain.ProfileInput{
				Content: []byte(content), Rendered: memory.RenderProfile([]byte(content)),
				SourceEventIDs: source,
			})
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "profile v%d (%d tokens)\n", profile.Version, profile.TokenCount)
			return nil
		},
	}
	cmd.Flags().StringVar(&file, "file", "", "path to a JSON profile document (required)")
	cmd.Flags().StringSliceVar(&source, "source-event", nil, "source event id (repeatable)")
	flags.bind(cmd)
	return cmd
}

func newForgetCmd() *cobra.Command {
	var (
		flags         curateFlags
		events, facts []string
		query, before string
		reason        string
		dryRun        bool
		dryRunSet     bool
	)
	cmd := &cobra.Command{
		Use:   "forget",
		Short: "Forget events, facts, a session, a query match, or everything before an instant",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load(config.Overrides{DBURL: flags.dbURL})
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			st, closeFn, err := openCandidateStore(ctx, cfg)
			if err != nil {
				return err
			}
			defer closeFn()
			scope, err := resolveScope(ctx, st, flags.tenant, flags.user, flags.userRef)
			if err != nil {
				return err
			}
			sel := domain.ForgetSelector{EventIDs: events, FactIDs: facts, SessionID: flags.session, Query: query}
			if before != "" {
				ts, err := parseBefore(before)
				if err != nil {
					return err
				}
				sel.Before = &ts
			}
			if !dryRunSet {
				dryRun = sel.Query != ""
			}
			res, err := st.Forget(ctx, scope, sel, dryRun)
			if err != nil {
				return err
			}
			enc := json.NewEncoder(cmd.OutOrStdout())
			enc.SetIndent("", "  ")
			return enc.Encode(map[string]any{
				"receipt_id": res.ReceiptID, "tombstones": res.Tombstones,
				"facts_closed": res.FactsClosed, "candidates": res.Candidates,
				"dry_run": dryRun, "reason": reason,
			})
		},
	}
	cmd.Flags().StringSliceVar(&events, "event", nil, "event id (repeatable)")
	cmd.Flags().StringSliceVar(&facts, "fact", nil, "fact id (repeatable)")
	cmd.Flags().StringVar(&flags.session, "session", "", "session id")
	cmd.Flags().StringVar(&query, "query", "", "forget facts matching this query")
	cmd.Flags().StringVar(&before, "before", "", "forget facts created before this date or RFC 3339 instant")
	cmd.Flags().StringVar(&reason, "reason", "user_request", "why the memory is being forgotten")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "report the effect without writing (default: true for --query)")
	cmd.Flags().StringVar(&flags.scopeKey, "scope-key", "", "project scope key")
	cmd.PreRun = func(cmd *cobra.Command, _ []string) {
		dryRunSet = cmd.Flags().Changed("dry-run")
	}
	addScopeFlags(cmd, &flags.dbURL, &flags.tenant, &flags.user, &flags.userRef)
	return cmd
}

func newCuratedEvent(flags curateFlags, scope domain.Scope, kind event.Kind) *event.Event {
	sessionID := flags.session
	if sessionID == "" {
		sessionID = uuid.Must(uuid.NewV7()).String()
	}
	ev := &event.Event{
		SchemaVersion: 1,
		EventID:       uuid.Must(uuid.NewV7()).String(),
		TenantID:      scope.TenantID,
		UserID:        scope.UserID,
		AgentID:       flags.agent,
		SessionID:     sessionID,
		BranchID:      uuid.Nil.String(),
		Ts:            time.Now().UTC().Format(time.RFC3339Nano),
		Kind:          kind,
		Provenance:    event.Provenance{Adapter: "cli", AdapterVersion: version.Version},
	}
	if flags.scopeKey != "" {
		ev.Extra = map[string]json.RawMessage{}
		key, err := json.Marshal(flags.scopeKey)
		if err == nil {
			ev.Extra["x-exp.scope_key"] = key
		}
	}
	return ev
}

// appendCurated appends the event, creating the cli session first when the
// caller did not name an existing one.
func appendCurated(ctx context.Context, st *postgres.Store, scope domain.Scope, ev *event.Event) (string, error) {
	if ev.Kind == event.KindNote || ev.Kind == event.KindDecision {
		if _, err := st.GetSession(ctx, scope, ev.SessionID); err != nil && !errors.Is(err, domain.ErrNotFound) {
			return "", err
		} else if errors.Is(err, domain.ErrNotFound) {
			start := &event.Event{
				SchemaVersion: 1,
				EventID:       uuid.Must(uuid.NewV7()).String(),
				TenantID:      scope.TenantID,
				UserID:        scope.UserID,
				AgentID:       ev.AgentID,
				SessionID:     ev.SessionID,
				BranchID:      uuid.Nil.String(),
				Ts:            time.Now().UTC().Format(time.RFC3339Nano),
				Kind:          event.KindSessionStart,
				Session:       &event.Session{Source: "startup"},
				Provenance:    event.Provenance{Adapter: "cli", AdapterVersion: version.Version},
			}
			if _, err := st.AppendEvents(ctx, scope, []event.Event{*start}, false); err != nil {
				return "", err
			}
		}
	}
	if _, err := st.AppendEvents(ctx, scope, []event.Event{*ev}, false); err != nil {
		return "", err
	}
	return ev.EventID, nil
}

func parseBefore(s string) (time.Time, error) {
	for _, layout := range []string{time.RFC3339, "2006-01-02"} {
		if ts, err := time.Parse(layout, s); err == nil {
			return ts, nil
		}
	}
	return time.Time{}, fmt.Errorf("--before must be a date (2006-01-02) or an RFC 3339 instant")
}
