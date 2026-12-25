package retrieve

import (
	"context"
	"errors"
	"log/slog"
	"slices"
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
	var res Result
	if strings.TrimSpace(q.Text) == "" {
		return res, nil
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
		res.Degraded = append(res.Degraded, code)
		res.Transient = r.Embedder != nil && code != llm.CodeDimMismatch
	}

	g, gctx := errgroup.WithContext(ctx)

	var factList, eventList, vectorList, graphList, decisionList, decisionVectorList, lessonList []Candidate
	var graphErr, vectorErr error
	if q.Decisions {
		g.Go(func() error {
			var err error
			decisionList, err = r.decisionCandidates(gctx, scope, sq, topK)
			return err
		})
		if len(vec) > 0 {
			g.Go(func() error {
				var err error
				decisionVectorList, err = r.decisionVectorCandidates(gctx, scope, sq, vec)
				return err
			})
		}
	}
	if q.Lessons {
		g.Go(func() error {
			var err error
			lessonList, err = r.lessonCandidates(gctx, scope, sq, topK)
			return err
		})
	}
	if q.Facts {
		g.Go(func() error {
			var err error
			factList, err = r.factCandidates(gctx, scope, sq, topK)
			return err
		})
		// The graph source is one more candidate list in the same fusion: it
		// contributes only when entities were written, and a failure degrades to
		// the other sources rather than failing the recall.
		g.Go(func() error {
			graphList, graphErr = r.graphCandidates(gctx, scope, sq)
			return nil
		})
	}
	if q.Journal() {
		g.Go(func() error {
			var err error
			eventList, err = r.eventCandidates(gctx, scope, sq, topK)
			return err
		})
	}
	if len(vec) > 0 && q.Facts {
		g.Go(func() error {
			var err error
			vectorList, err = r.vectorCandidates(gctx, scope, sq, vec)
			if errors.Is(err, domain.ErrVectorIndex) && gctx.Err() == nil {
				vectorErr, err = err, nil
			}
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return Result{}, err
	}
	if graphErr != nil {
		slog.Warn("graph recall failed", "err", graphErr)
		res.Degraded = append(res.Degraded, DegradedGraph)
		res.Transient = true
	}
	if vectorErr != nil {
		slog.Warn("vector recall failed", "err", vectorErr)
		res.Degraded = append(res.Degraded, DegradedVector)
		res.Transient = true
	}
	eventList = currentSessionLast(eventList, q.CurrentSession)
	stores := [][][]Candidate{
		{factList, vectorList, graphList}, {eventList}, {decisionList, decisionVectorList}, {lessonList},
	}
	var temporal []Candidate
	// An explicit valid_at already pins the time; otherwise a window the query
	// names becomes one more ranked list.
	if q.ValidAt == nil {
		if window, ok := ParseTimeRange(q.Text, r.now()); ok {
			temporal = temporalCandidates(window, slices.Concat(stores...)...)
		}
	}

	fused := fuseStores(pol.Retrieval.RRFK, stores, temporal)
	fused = FilterTemporal(fused, q.ValidAt)
	kinds := q.Kinds
	if len(kinds) > 0 {
		kinds = slices.Clone(kinds)
		if q.Decisions {
			kinds = append(kinds, KindDecision)
		}
		if q.Lessons {
			kinds = append(kinds, KindLesson)
		}
	}
	fused = FilterKinds(fused, kinds)
	fused = FilterTags(fused, q.Tags)
	fused = dropRestated(preferLessons(fused))
	var picked []Candidate
	if rp := pol.Retrieval.Rerank; rp == nil || !rp.Enabled {
		picked = MMR(fused, topK, pol.Retrieval.MMRLambda)
	} else {
		var code string
		picked, code = r.rerank(ctx, q.Text, fused, *rp, pol.Retrieval.MMRLambda, topK)
		if code != "" {
			res.Degraded = append(res.Degraded, code)
			res.Transient = res.Transient || r.Reranker != nil
		}
	}

	res.Items = make([]Item, 0, len(picked))
	for _, c := range picked {
		res.Items = append(res.Items, Item{
			ID:         c.ID,
			Kind:       c.Kind,
			Content:    c.Content,
			Score:      c.Fused,
			Confidence: c.Confidence,
			ValidFrom:  candidateTime(c),
			ValidTo:    c.ValidTo,
			Provenance: c.Provenance,
			SessionID:  c.SessionID,
			Sources:    strings.Split(c.Source, "+"),
			Status:     c.Status,
		})
	}
	return res, nil
}
