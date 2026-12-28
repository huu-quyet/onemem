package app

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/adapter/vectorindex"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/usecase/vectorsync"
)

// NewVectorIndex builds the client of the configured external index.
func NewVectorIndex(v config.VectorBackend) (domain.VectorIndex, error) {
	return vectorindex.New(vectorindex.Options{Backend: v.Backend, URL: v.URL, APIKey: v.APIKey, SearchTimeout: v.Timeout})
}

// startVectorIndex keeps the external index equal to the database, or stops
// queueing for one that is no longer configured.
func (s *server) startVectorIndex(ctx context.Context, instance string) error {
	v := s.Config.Vectors
	if !v.External() {
		old, err := s.store.VectorTarget(ctx)
		// Before "onemem migrate" ran there is nothing to leave, and the server has to
		// start so that /readyz can report the old schema.
		if postgres.IsNotMigrated(err) {
			return nil
		}
		if err != nil || old.Backend == "" {
			return err
		}
		if err := s.store.SetVectorTarget(ctx, "", ""); err != nil {
			return fmt.Errorf("leave the vector index: %w", err)
		}
		slog.Warn("pgvector answers searches again; the external collection still holds vectors and forgetting no longer reaches it: "+
			"delete it only if no other server uses it",
			"backend", old.Backend, "collection", old.Collection)
		return nil
	}
	idx, err := NewVectorIndex(v)
	if err != nil {
		return err
	}
	meta, err := s.store.IndexMeta(ctx)
	if err != nil {
		return err
	}
	// The instance differs between databases, also after a dump of one was restored
	// as another or on another PostgreSQL server. A physical copy of a whole server
	// needs its own prefix.
	namespace := v.Prefix + "_" + strings.ReplaceAll(instance, "-", "_") + "_"
	collection := fmt.Sprintf("%sv%d_%d", namespace, meta.Version, meta.Dim)
	worker := vectorsync.New(s.store, idx, namespace, collection, meta.Dim)
	background(ctx, "vector index worker", worker.Run)
	if s.metrics != nil {
		go s.runVectorGauge(ctx, 30*time.Second)
	}
	slog.Info("vector index configured", "backend", v.Backend, "collection", collection)
	return nil
}

func (s *server) runVectorGauge(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if q, err := s.store.VectorQueue(ctx); err == nil {
			s.metrics.SetVectorBacklog(q.Waiting, q.Oldest)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// VectorReport compares the external index with the database.
type VectorReport struct {
	vectorsync.Difference
	Target domain.VectorTarget
	Queue  postgres.VectorQueue
}

// VerifyVectors looks up the id of every stored vector in the index. Changes that
// wait in the queue explain a difference while the server runs.
func VerifyVectors(ctx context.Context, admin *postgres.Admin, idx domain.VectorIndex) (VectorReport, error) {
	var r VectorReport
	var err error
	if r.Target, r.Queue, err = admin.VectorState(ctx); err != nil {
		return r, err
	}
	if r.Target.Backend != idx.Backend() {
		return r, fmt.Errorf("the database copies its vectors to %q, not to %s: start the server with this backend first", r.Target.Backend, idx.Backend())
	}
	r.Difference, err = vectorsync.Compare(ctx, admin, idx, r.Target.Collection, nil)
	return r, err
}
