package cli

import (
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/huu-quyet/onemem/internal/app"
	"github.com/huu-quyet/onemem/internal/platform/config"
)

func newVectorsCmd() *cobra.Command {
	var dbURL string
	cmd := &cobra.Command{Use: "vectors", Short: "Inspect and rebuild the copy of the fact vectors in Qdrant or Milvus"}
	cmd.PersistentFlags().StringVar(&dbURL, "db-url", "", "PostgreSQL connection string of the schema owner (default ONEMEM_ADMIN_DB_URL, then ONEMEM_DB_URL)")

	cmd.AddCommand(&cobra.Command{
		Use:   "status",
		Short: "Show which index is used and how far it is behind",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			admin, err := openOwner(dbURL)
			if err != nil {
				return err
			}
			defer admin.Close(cmd.Context())
			target, queue, err := admin.VectorState(cmd.Context())
			if err != nil {
				return err
			}
			for _, name := range target.Retired {
				fmt.Fprintf(cmd.OutOrStdout(), "left behind: %s\n", name)
			}
			if target.Backend == "" {
				fmt.Fprintln(cmd.OutOrStdout(), "backend=pgvector")
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "backend=%s collection=%s ready=%t waiting=%d oldest=%s\n",
				target.Backend, target.Collection, target.Ready, queue.Waiting, queue.Oldest.Round(time.Second))
			return nil
		},
	}, &cobra.Command{
		Use:   "verify",
		Short: "Compare the index with the database; exits 1 when they differ",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			v, err := config.LoadVectorBackend()
			if err != nil {
				return err
			}
			if !v.External() {
				return errors.New("ONEMEM_VECTOR_BACKEND is pgvector: there is no copy to compare")
			}
			idx, err := app.NewVectorIndex(v)
			if err != nil {
				return err
			}
			admin, err := openOwner(dbURL)
			if err != nil {
				return err
			}
			defer admin.Close(cmd.Context())
			r, err := app.VerifyVectors(cmd.Context(), admin, idx)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "stored=%d copied=%d missing=%d extra=%d waiting=%d\n", r.Stored, r.Copied, r.Missing, r.Extra, r.Queue.Waiting)
			if r.Missing != 0 || r.Extra != 0 {
				return exitError{code: 1}
			}
			return nil
		},
	}, &cobra.Command{
		Use:   "reindex",
		Short: "Make the next server start build the index from nothing",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			admin, err := openOwner(dbURL)
			if err != nil {
				return err
			}
			defer admin.Close(cmd.Context())
			if err := admin.ForgetVectorTarget(cmd.Context(), ownerDSN(dbURL)); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "the next `onemem serve` builds the vector index again; pgvector answers until it is complete")
			return nil
		},
	})
	return cmd
}
