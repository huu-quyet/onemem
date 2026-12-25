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

// RegistryStore is the slice of the persistence contract the registry
// embedding worker needs.
type RegistryStore interface {
	PendingRegistryEmbeddings(ctx context.Context, limit int) ([]domain.RegistryWorkItem, error)
	SkillByID(ctx context.Context, s domain.Scope, id string) (domain.Skill, error)
	ProcedureByID(ctx context.Context, s domain.Scope, id string) (domain.Procedure, error)
	SetSkillEmbedding(ctx context.Context, s domain.Scope, id, model string, vec []float32) error
	SetProcedureEmbedding(ctx context.Context, s domain.Scope, id, model string, vec []float32) error
	DecisionByID(ctx context.Context, s domain.Scope, id string) (domain.Decision, error)
	SetDecisionEmbedding(ctx context.Context, s domain.Scope, id, model string, vec []float32) error
	DeferEmbedding(ctx context.Context, s domain.Scope, kind, id string) error
	BumpCold(ctx context.Context, s domain.Scope, n int64) error
	BumpHot(ctx context.Context, s domain.Scope, n int64) error
}

// RegistryWorker drains the decisions, skill and procedure versions that lack a
// vector, so a deployment with an embedder ranks them by similarity. It follows the
// fact worker's rules: coordinates from the queue, content read inside the
// tenant scope, one guarded write per row, no request transaction.
type RegistryWorker struct {
	store RegistryStore
	emb   llm.Embedder
	batch int
	log   *slog.Logger
}

// NewRegistry builds a registry embedding worker. batch caps how many queue
// rows one pass claims.
func NewRegistry(st RegistryStore, emb llm.Embedder, batch int) *RegistryWorker {
	if batch <= 0 {
		batch = 64
	}
	return &RegistryWorker{store: st, emb: emb, batch: batch, log: slog.Default()}
}

// Backfill embeds pending rows until the queue is empty, a pass writes
// nothing, or ctx ends.
func (w *RegistryWorker) Backfill(ctx context.Context) (Result, error) {
	var res Result
	if w.emb == nil {
		return res, errors.New("embedding: no embedder configured")
	}
	for {
		if ctx.Err() != nil {
			return res, nil
		}
		items, err := w.store.PendingRegistryEmbeddings(ctx, w.batch)
		if err != nil {
			return res, fmt.Errorf("claim registry work: %w", err)
		}
		if len(items) == 0 {
			return res, nil
		}
		before := res.Embedded
		if err := w.process(ctx, items, &res); err != nil {
			return res, err
		}
		// As in the fact worker: nothing written means a failing endpoint.
		if res.Embedded == before {
			return res, nil
		}
	}
}

// Run keeps draining until ctx is cancelled.
func (w *RegistryWorker) Run(ctx context.Context) error {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			res, err := w.Backfill(ctx)
			if err != nil {
				w.log.Warn("registry embedding backfill failed", "err", err)
				continue
			}
			if res.Embedded > 0 {
				w.log.Info("embedded registry rows", "count", res.Embedded, "failed", res.Failed)
			}
		}
	}
}

// registryRow is one readable pending row.
type registryRow struct {
	kind string
	id   string
	text string
}

// process handles one batch grouped by user, so each epoch is bumped once per
// user: the cold one keys the skill and procedure caches, the hot one the
// recalled decisions.
func (w *RegistryWorker) process(ctx context.Context, items []domain.RegistryWorkItem, res *Result) error {
	byUser := make(map[domain.Scope][]domain.RegistryWorkItem, len(items))
	var order []domain.Scope
	for _, it := range items {
		scope := domain.Scope{TenantID: it.TenantID, UserID: it.UserID}
		if _, seen := byUser[scope]; !seen {
			order = append(order, scope)
		}
		byUser[scope] = append(byUser[scope], it)
	}
	model := w.emb.Model()
	for _, scope := range order {
		rows, err := w.read(ctx, scope, byUser[scope])
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			continue
		}
		texts := make([]string, len(rows))
		for i, r := range rows {
			texts[i] = r.text
		}
		var wrote, decisions int
		for i, got := range embedAll(ctx, w.emb, texts) {
			r := rows[i]
			if got.failed {
				res.Failed++
				if err := w.store.DeferEmbedding(ctx, scope, r.kind, r.id); err != nil {
					return fmt.Errorf("defer %s embedding %s: %w", r.kind, r.id, err)
				}
				continue
			}
			if got.vector == nil {
				continue
			}
			var err error
			switch r.kind {
			case domain.RegistryKindSkill:
				err = w.store.SetSkillEmbedding(ctx, scope, r.id, model, got.vector)
			case domain.RegistryKindProcedure:
				err = w.store.SetProcedureEmbedding(ctx, scope, r.id, model, got.vector)
			case domain.RegistryKindDecision:
				err = w.store.SetDecisionEmbedding(ctx, scope, r.id, model, got.vector)
			}
			if err != nil {
				if errors.Is(err, domain.ErrNotFound) {
					continue // deprecated or embedded by another worker meanwhile
				}
				return fmt.Errorf("write %s embedding %s: %w", r.kind, r.id, err)
			}
			wrote++
			if r.kind == domain.RegistryKindDecision {
				decisions++
			}
		}
		res.Embedded += wrote
		// A shared row belongs to no single user. Its embedding only changes which
		// rows are selected, and the cold cache key names those.
		if decisions > 0 {
			if err := w.store.BumpHot(ctx, scope, 1); err != nil {
				return fmt.Errorf("bump hot epoch: %w", err)
			}
		}
		if wrote > decisions && scope.UserID != "" {
			if err := w.store.BumpCold(ctx, scope, 1); err != nil {
				return fmt.Errorf("bump cold epoch: %w", err)
			}
		}
	}
	return nil
}

// read loads the embedding text of every pending row of one user. A row that
// vanished or was deprecated since the claim is skipped.
func (w *RegistryWorker) read(ctx context.Context, scope domain.Scope, items []domain.RegistryWorkItem) ([]registryRow, error) {
	out := make([]registryRow, 0, len(items))
	for _, it := range items {
		var text string
		switch it.Kind {
		case domain.RegistryKindSkill:
			sk, err := w.store.SkillByID(ctx, scope, it.ID)
			if errors.Is(err, domain.ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("read skill %s: %w", it.ID, err)
			}
			if sk.Status == domain.RegistryDeprecated {
				continue
			}
			text = domain.SkillEmbeddingText(sk)
		case domain.RegistryKindProcedure:
			p, err := w.store.ProcedureByID(ctx, scope, it.ID)
			if errors.Is(err, domain.ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("read procedure %s: %w", it.ID, err)
			}
			if p.Status == domain.RegistryDeprecated {
				continue
			}
			text = domain.ProcedureEmbeddingText(p)
		case domain.RegistryKindDecision:
			d, err := w.store.DecisionByID(ctx, scope, it.ID)
			if errors.Is(err, domain.ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("read decision %s: %w", it.ID, err)
			}
			if d.Status != domain.DecisionAccepted && d.Status != domain.DecisionProposed {
				continue
			}
			text = domain.DecisionEmbeddingText(d)
		default:
			w.log.Warn("unknown registry work kind", "kind", it.Kind, "id", it.ID)
			continue
		}
		if text == "" {
			continue
		}
		out = append(out, registryRow{kind: it.Kind, id: it.ID, text: text})
	}
	return out, nil
}
