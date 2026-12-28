package retrieve

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/fts"
	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/usecase/assemble"
)

// Retriever fuses the retrieval sources. Store is the only required field: with
// no Embedder the semantic source is skipped and the result is lexical.
type Retriever struct {
	Store Store
	// Embedder embeds the query. Nil means "no embedding provider configured".
	Embedder llm.Embedder
	// EmbedDeadline bounds the query embedding. Zero uses the embedder's
	// QueryTimeout (ONEMEM_EMBEDDING_QUERY_TIMEOUT_MS) when it reports one,
	// else DefaultEmbedDeadline.
	EmbedDeadline time.Duration
	// Reranker reorders the fused top candidates when the policy enables it.
	// Nil means no rerank profile is configured and the stage degrades.
	Reranker llm.Reranker
	// Now is the clock the temporal parser resolves "yesterday" against. Nil
	// means time.Now in UTC.
	Now func() time.Time
}

// Query is a retrieval request after validation.
type Query struct {
	Text          string
	TopK          int
	Kinds         []string
	MinConfidence float64
	ValidAt       *time.Time
	Tags          []string
	// Facts runs the fact and journal sources. Kinds narrows them; empty means
	// every fact kind.
	Facts bool
	// Decisions adds the accepted decisions in force to the sources; Proposed
	// adds the ones still waiting for a person.
	Decisions bool
	Proposed  bool
	// CurrentSession ranks the turns of this session after all others. Empty
	// treats every session alike.
	CurrentSession string
	// Lessons adds what went wrong before and how to avoid it.
	Lessons bool
}

// Journal reports whether raw turns are searched. A turn carries no confidence,
// so a confidence floor leaves them out.
func (q Query) Journal() bool { return q.Facts && q.MinConfidence <= 0 }

// DegradedGraph means the graph source failed and the others answered alone.
const DegradedGraph = "graph_unavailable"

// DegradedVector means the external vector index failed. Facts were found by their
// words and links alone. Decisions keep their vectors in PostgreSQL.
const DegradedVector = "vector_unavailable"

// SourceJournal names the source of raw turns. Their kind is `event`, which is
// also a kind of fact, so only the source tells them apart.
const SourceJournal = "event_fts"

// Item is one fused, ready-to-render result.
type Item struct {
	ID         string
	Kind       string
	Content    string
	Score      float64
	Confidence float64
	ValidFrom  time.Time
	ValidTo    *time.Time
	Provenance []string
	SessionID  string
	Sources    []string
	// Status is set on decisions only.
	Status string
}

// Result is a fused recall. Degraded lists the degrade codes that applied, in
// the order they were detected; it never makes the call fail.
type Result struct {
	Items    []Item
	Degraded []string
	// Transient is true when a configured source failed. The same query may do
	// better a moment later, so the result must not be cached.
	Transient bool
}

// Facts keeps the original entry point working: one lexical source, mapped to the
// assemble fact shape. New callers should use Recall.
func (r *Retriever) Facts(ctx context.Context, scope domain.Scope, q domain.Query, pol policy.Policy) ([]assemble.Fact, error) {
	if strings.TrimSpace(q.Text) == "" {
		return nil, nil
	}
	if q.Limit <= 0 || q.Limit > pol.Retrieval.TopK {
		q.Limit = pol.Retrieval.TopK
	}
	hits, err := r.Store.RecallFacts(ctx, scope, q)
	if err != nil {
		return nil, err
	}
	if len(hits) == 0 && len(fts.Terms(q.Text)) > 1 {
		q.Any = true
		if hits, err = r.Store.RecallFacts(ctx, scope, q); err != nil {
			return nil, err
		}
	}
	out := make([]assemble.Fact, 0, len(hits))
	for _, h := range hits {
		out = append(out, assemble.Fact{
			ID:         h.ID,
			Kind:       h.Kind,
			Content:    h.Statement,
			Provenance: strings.Join(h.SourceEventIDs, ","),
			Confidence: h.Confidence,
			Score:      h.Score,
			ValidFrom:  h.ValidFrom,
			ValidTo:    h.ValidTo,
		})
	}
	return out, nil
}

func (r *Retriever) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now().UTC()
}

// Recall runs every enabled source, fuses them with RRF and diversifies with
// MMR. Model failures only add degrade codes.
func (r *Retriever) Recall(ctx context.Context, scope domain.Scope, q Query, pol policy.Policy) (Result, error) {
	found, err := r.Search(ctx, scope, q, pol)
	if err != nil {
		return Result{}, err
	}
	return found.Rank(ctx, q.CurrentSession), nil
}

// Search reads every enabled source. Rank then orders what it found, and
// q.CurrentSession plays no part until then.
func (r *Retriever) Search(ctx context.Context, scope domain.Scope, q Query, pol policy.Policy) (*Found, error) {
	f := &Found{retriever: *r, query: q, policy: pol}
	if strings.TrimSpace(q.Text) == "" {
		return f, nil
	}
	if r.Reranker != nil {
		f.retriever.Reranker = &onceReranker{Reranker: r.Reranker}
	}
	topK := q.TopK
	if topK <= 0 {
		topK = pol.Retrieval.TopK
	}
	candK := pol.Retrieval.CandidateK
	if candK < topK {
		candK = topK
	}
	if candK <= 0 {
		candK = topK
	}
	sq := domain.Query{
		Text:          q.Text,
		Limit:         candK,
		MinConfidence: q.MinConfidence,
		Kinds:         q.Kinds,
		ValidAt:       q.ValidAt,
		Proposed:      q.Proposed,
	}

	vec, code := r.queryVector(ctx, q.Text)
	if code != "" {
		f.degraded = append(f.degraded, code)
		f.transient = r.Embedder != nil && code != llm.CodeDimMismatch
	}

	g, gctx := errgroup.WithContext(ctx)

	var graphErr, vectorErr error
	if q.Decisions {
		g.Go(func() error {
			var err error
			f.decisions, err = r.decisionCandidates(gctx, scope, sq, topK)
			return err
		})
		if len(vec) > 0 {
			g.Go(func() error {
				var err error
				f.decisionVectors, err = r.decisionVectorCandidates(gctx, scope, sq, vec)
				return err
			})
		}
	}
	if q.Lessons {
		g.Go(func() error {
			var err error
			f.lessons, err = r.lessonCandidates(gctx, scope, sq, topK)
			return err
		})
	}
	if q.Facts {
		g.Go(func() error {
			var err error
			f.facts, err = r.factCandidates(gctx, scope, sq, topK)
			return err
		})
		// The graph source is one more candidate list in the same fusion: it
		// contributes only when entities were written, and a failure degrades to
		// the other sources rather than failing the recall.
		g.Go(func() error {
			f.graph, graphErr = r.graphCandidates(gctx, scope, sq)
			return nil
		})
	}
	if q.Journal() {
		g.Go(func() error {
			var err error
			f.turns, err = r.eventCandidates(gctx, scope, sq, topK)
			return err
		})
	}
	if len(vec) > 0 && q.Facts {
		g.Go(func() error {
			var err error
			f.vectors, err = r.vectorCandidates(gctx, scope, sq, vec)
			if errors.Is(err, domain.ErrVectorIndex) && gctx.Err() == nil {
				vectorErr, err = err, nil
			}
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	if graphErr != nil {
		slog.Warn("graph recall failed", "err", graphErr)
		f.degraded = append(f.degraded, DegradedGraph)
		f.transient = true
	}
	if vectorErr != nil {
		slog.Warn("vector recall failed", "err", vectorErr)
		f.degraded = append(f.degraded, DegradedVector)
		f.transient = true
	}
	// An explicit valid_at already pins the time; otherwise a window the query
	// names becomes one more ranked list.
	if q.ValidAt == nil {
		if window, ok := ParseTimeRange(q.Text, r.now()); ok {
			f.window = &window
		}
	}
	f.topK = topK
	return f, nil
}
