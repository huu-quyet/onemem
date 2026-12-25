package embedding

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/llm"
)

// Store is the slice of the persistence contract the embedding worker needs.
// Keeping it narrow lets the worker be tested against a fake.
type Store interface {
	IndexMeta(ctx context.Context) (domain.IndexMeta, error)
	PendingEmbeddings(ctx context.Context, limit int) ([]domain.WorkItem, error)
	FactStatement(ctx context.Context, s domain.Scope, factID string) (string, error)
	SetFactEmbedding(ctx context.Context, s domain.Scope, factID, model string, vec []float32) error
	DeferEmbedding(ctx context.Context, s domain.Scope, kind, id string) error
	BumpHot(ctx context.Context, s domain.Scope, n int64) error
}

// Result counts one backfill pass.
type Result struct {
	Embedded int
	Failed   int
}

// Worker drains facts that lack a vector. It never runs inside a request
// transaction and never holds an elevated role: it reads only coordinates from
// the queue, re-enters each tenant scope for content, and writes one vector at
// a time.
type Worker struct {
	store Store
	emb   llm.Embedder
	batch int
	log   *slog.Logger
}

// New builds a worker. batch caps how many queue rows one pass claims.
func New(st Store, emb llm.Embedder, batch int) *Worker {
	if batch <= 0 {
		batch = 64
	}
	return &Worker{store: st, emb: emb, batch: batch, log: slog.Default()}
}

// Backfill embeds one batch and returns when the queue is empty or ctx ends.
func (w *Worker) Backfill(ctx context.Context) (Result, error) {
	var res Result
	if w.emb == nil {
		return res, errors.New("embedding: no embedder configured")
	}
	for {
		if err := ctx.Err(); err != nil {
			return res, nil
		}
		items, err := w.store.PendingEmbeddings(ctx, w.batch)
		if err != nil {
			return res, fmt.Errorf("claim work: %w", err)
		}
		if len(items) == 0 {
			return res, nil
		}
		before := res.Embedded
		if err := w.process(ctx, items, &res); err != nil {
			return res, err
		}
		// A pass that wrote nothing means the model endpoint is failing. Run
		// continues on its next tick, which paces the attempts.
		if res.Embedded == before {
			return res, nil
		}
	}
}

// Run keeps draining until ctx is cancelled.
func (w *Worker) Run(ctx context.Context) error {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			res, err := w.Backfill(ctx)
			if err != nil {
				w.log.Warn("embedding backfill failed", "err", err)
				continue
			}
			if res.Embedded > 0 {
				w.log.Info("embedded facts", "count", res.Embedded, "failed", res.Failed)
			}
		}
	}
}

// process handles one claimed batch grouped by user so the hot epoch is bumped
// once per user instead of once per fact.
func (w *Worker) process(ctx context.Context, items []domain.WorkItem, res *Result) error {
	byUser := make(map[domain.Scope][]domain.WorkItem, len(items))
	for _, it := range items {
		scope := domain.Scope{TenantID: it.TenantID, UserID: it.UserID}
		byUser[scope] = append(byUser[scope], it)
	}
	model := w.emb.Model()
	for scope, group := range byUser {
		var ids, texts []string
		for _, it := range group {
			text, err := w.store.FactStatement(ctx, scope, it.FactID)
			if err != nil {
				if errors.Is(err, domain.ErrNotFound) {
					continue // forgotten between claim and read
				}
				return fmt.Errorf("read fact %s: %w", it.FactID, err)
			}
			if text == "" {
				continue
			}
			ids = append(ids, it.FactID)
			texts = append(texts, text)
		}
		if len(ids) == 0 {
			continue
		}
		var wrote int
		for i, got := range embedAll(ctx, w.emb, texts) {
			if got.failed {
				res.Failed++
				if err := w.store.DeferEmbedding(ctx, scope, domain.EmbeddingKindFact, ids[i]); err != nil {
					return fmt.Errorf("defer embedding %s: %w", ids[i], err)
				}
				continue
			}
			if got.vector == nil {
				continue
			}
			if err := w.store.SetFactEmbedding(ctx, scope, ids[i], model, got.vector); err != nil {
				if errors.Is(err, domain.ErrNotFound) {
					continue
				}
				return fmt.Errorf("write embedding %s: %w", ids[i], err)
			}
			wrote++
		}
		res.Embedded += wrote
		if wrote > 0 {
			if err := w.store.BumpHot(ctx, scope, 1); err != nil {
				return fmt.Errorf("bump hot epoch: %w", err)
			}
		}
	}
	return nil
}
