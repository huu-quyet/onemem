package cli

import (
	"context"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/huu-quyet/onemem/internal/adapter/modelclient"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/usecase/embedding"
)

func newEmbedCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "embed",
		Short: "Initialize, backfill and inspect the vector index",
		Args:  cobra.NoArgs,
	}
	cmd.AddCommand(newEmbedInitCmd(), newEmbedBackfillCmd(), newEmbedStatusCmd())
	return cmd
}

func newEmbedInitCmd() *cobra.Command {
	var model, dbURL string
	var dim int
	var reset, backupTaken bool
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Set the embedding model and width: alter the vector columns and bump the index version",
		Long: "Records the embedding model and dimension in index_meta and rebuilds the four\n" +
			"vector columns, their HNSW index and the v_active_facts view at the new width in one\n" +
			"transaction. Refuses while `onemem serve` holds the database lock, and refuses when vectors\n" +
			"already exist for another model or width unless --reset-embeddings is passed together with\n" +
			"--i-have-a-backup (the reset deletes every stored vector).",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := validateEmbedInit(model, dim, reset, backupTaken); err != nil {
				return err
			}
			cfg, err := config.Load(config.Overrides{DBURL: dbURL})
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			admin, err := postgres.OpenAdmin(ctx, cfg.DBURL)
			if err != nil {
				return err
			}
			defer admin.Close(ctx)
			// The serve lock is taken inside the DDL transaction, so there is
			// no window between the check and the change.
			res, err := admin.SetIndexMeta(ctx, model, dim, reset)
			if err != nil {
				return err
			}
			fmt.Printf("postgres: index_version=%d model=%s dim=%d altered=%t cleared=%d\n",
				res.Version, model, dim, res.Altered, res.Cleared)
			if res.Cleared > 0 {
				fmt.Println("run `onemem embed backfill` to re-embed the cleared rows")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&model, "model", "", "embedding model name recorded in index_meta")
	cmd.Flags().IntVar(&dim, "dim", 0, "vector dimension (must match the model)")
	cmd.Flags().BoolVar(&reset, "reset-embeddings", false, "delete every stored vector so the model or width can change (needs --i-have-a-backup)")
	cmd.Flags().BoolVar(&backupTaken, "i-have-a-backup", false, "confirm a database backup exists before --reset-embeddings deletes vectors")
	cmd.Flags().StringVar(&dbURL, "db-url", "", "PostgreSQL connection string")
	return cmd
}

// validateEmbedInit checks the flags before any connection is opened. A reset
// deletes vectors that cost model calls to rebuild, so it needs an explicit
// backup confirmation.
func validateEmbedInit(model string, dim int, reset, backupTaken bool) error {
	if strings.TrimSpace(model) == "" {
		return fmt.Errorf("--model is required")
	}
	if dim <= 0 {
		return fmt.Errorf("--dim must be positive")
	}
	if dim > postgres.MaxIndexedDim {
		return fmt.Errorf("--dim %d exceeds the %d-dimension HNSW limit", dim, postgres.MaxIndexedDim)
	}
	if reset && !backupTaken {
		return fmt.Errorf("--reset-embeddings deletes every stored vector; take a backup (docs/operations.md) and pass --i-have-a-backup")
	}
	return nil
}

func newEmbedBackfillCmd() *cobra.Command {
	var dbURL string
	var batch int
	cmd := &cobra.Command{
		Use:   "backfill",
		Short: "Embed every fact that still has no vector",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(config.Overrides{DBURL: dbURL})
			if err != nil {
				return err
			}
			models, err := config.LoadModels()
			if err != nil {
				return err
			}
			if !models.Embedding.Configured() {
				return fmt.Errorf("no embedding model configured: set ONEMEM_EMBEDDING_BASE_URL and ONEMEM_EMBEDDING_MODEL")
			}
			client, err := modelclient.NewEmbedder(models.Embedding)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			st, closeFn, err := openEmbedStore(ctx, cfg)
			if err != nil {
				return err
			}
			defer closeFn()
			meta, err := st.IndexMeta(ctx)
			if err != nil {
				return err
			}
			if meta.Dim != client.Dim() {
				return fmt.Errorf("model produces %d dimensions but the index holds %d; run embed init first", client.Dim(), meta.Dim)
			}
			res, err := embedding.New(st, client, batch).Backfill(ctx)
			fmt.Printf("embedded=%d failed=%d\n", res.Embedded, res.Failed)
			return err
		},
	}
	cmd.Flags().IntVar(&batch, "batch", 64, "facts claimed per pass")
	cmd.Flags().StringVar(&dbURL, "db-url", "", "PostgreSQL connection string")
	return cmd
}

func newEmbedStatusCmd() *cobra.Command {
	var dbURL string
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show the index configuration and how many facts still need a vector",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(config.Overrides{DBURL: dbURL})
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			admin, err := postgres.OpenAdmin(ctx, cfg.DBURL)
			if err != nil {
				return err
			}
			defer admin.Close(ctx)
			status, err := admin.EmbeddingStatus(ctx)
			if err != nil {
				return err
			}
			printEmbedStatus(status.Meta.Model, status.Meta.Dim, status.Meta.Version, status.Facts, status.Missing)
			return nil
		},
	}
	cmd.Flags().StringVar(&dbURL, "db-url", "", "PostgreSQL connection string")
	return cmd
}

func printEmbedStatus(model string, dim int, version int64, facts, missing int) {
	fmt.Printf("model=%s dim=%d index_version=%d facts=%d missing=%d\n", model, dim, version, facts, missing)
}

// embedStore is the subset the backfill needs.
type embedStore interface {
	embedding.Store
	Close()
}

func openEmbedStore(ctx context.Context, cfg config.Config) (embedStore, func(), error) {
	st, err := postgres.Open(ctx, cfg.DBURL)
	if err != nil {
		return nil, nil, err
	}
	return st, st.Close, nil
}
