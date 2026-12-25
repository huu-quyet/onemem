package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/huu-quyet/onemem/internal/adapter/postgres"
)

// newGroupCmd manages the groups that own skills and procedures. It needs the
// owner DSN, and works in every mode: a federated tenant may keep memberships here
// when its tokens carry none.
func newGroupCmd() *cobra.Command {
	var dbURL, tenant, ref string
	cmd := &cobra.Command{Use: "group", Short: "Manage groups that share skills and procedures"}
	cmd.PersistentFlags().StringVar(&dbURL, "db-url", "", "PostgreSQL connection string of the schema owner (default ONEMEM_ADMIN_DB_URL, then ONEMEM_DB_URL)")
	cmd.PersistentFlags().StringVar(&tenant, "tenant", "local", "tenant slug")

	add := func(use, short string, needsRef bool, run func(*cobra.Command, *postgres.Admin) error) *cobra.Command {
		sub := &cobra.Command{Use: use, Short: short, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := openOwner(dbURL)
			if err != nil {
				return err
			}
			defer a.Close(cmd.Context())
			return run(cmd, a)
		}}
		if needsRef {
			sub.Flags().StringVar(&ref, "ref", "", "your own id of the group, for example an org path (required)")
			_ = sub.MarkFlagRequired("ref")
		}
		cmd.AddCommand(sub)
		return sub
	}

	var name string
	create := add("create", "Create a group, or rename an existing one", true, func(cmd *cobra.Command, a *postgres.Admin) error {
		return a.CreateGroup(cmd.Context(), tenant, ref, name)
	})
	create.Flags().StringVar(&name, "name", "", "display name (default: the ref)")

	var yes bool
	remove := add("delete", "Delete a group with its memberships, skills and procedures", true, func(cmd *cobra.Command, a *postgres.Admin) error {
		if !yes {
			return errors.New("this deletes every skill and procedure of the group and cannot be undone: pass --yes")
		}
		gone, err := a.DeleteGroup(cmd.Context(), tenant, ref)
		if err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "deleted %s: %d members, %d skill versions, %d procedure versions\n",
			ref, len(gone.Members), gone.Skills, gone.Procedures)
		return nil
	})
	remove.Flags().BoolVar(&yes, "yes", false, "confirm the deletion")

	var user string
	for _, sub := range []*cobra.Command{
		add("add-member", "Make a user a member of a group", true, func(cmd *cobra.Command, a *postgres.Admin) error {
			return a.AddGroupMember(cmd.Context(), tenant, ref, user)
		}),
		add("remove-member", "End a membership kept here; a credential may still assert the group", true, func(cmd *cobra.Command, a *postgres.Admin) error {
			return a.RemoveGroupMember(cmd.Context(), tenant, ref, user)
		}),
	} {
		sub.Flags().StringVar(&user, "user", "", "external ref of the user (required)")
		_ = sub.MarkFlagRequired("user")
	}

	var asJSON bool
	list := add("list", "List the groups of a tenant with their members", false, func(cmd *cobra.Command, a *postgres.Admin) error {
		rows, err := a.ListGroups(cmd.Context(), tenant)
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
			fmt.Fprintln(out, "no groups")
			return nil
		}
		for _, g := range rows {
			fmt.Fprintf(out, "%s  %s  skills=%d procedures=%d  members: %s\n", g.Ref, g.Name, g.Skills, g.Procedures, strings.Join(g.Members, ", "))
		}
		return nil
	})
	list.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}
