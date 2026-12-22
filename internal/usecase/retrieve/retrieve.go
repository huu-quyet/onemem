package retrieve

import (
	"context"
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
}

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
}

// Result is a fused recall. Degraded lists the degrade codes that applied, in
// the order they were detected; it never makes the call fail.
type Result struct {
	Items    []Item
	Degraded []string
}

// Facts keeps the P0 entry point working: one lexical source, mapped to the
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
	}

	vec, code := r.queryVector(ctx, q.Text)
	if code != "" {
		res.Degraded = append(res.Degraded, code)
	}

	var lists [][]Candidate
	g, gctx := errgroup.WithContext(ctx)

	var factList, eventList, vectorList, graphList []Candidate
	g.Go(func() error {
		var err error
		factList, err = r.factCandidates(gctx, scope, sq, topK)
		return err
	})
	// The graph source is a fourth candidate list in the same fusion: it
	// contributes only when entities were written, and a failure degrades to
	// the other sources rather than failing the recall.
	g.Go(func() error {
		var err error
		graphList, err = r.graphCandidates(gctx, scope, sq)
		if err != nil {
			graphList = nil
		}
		return nil
	})
	if q.MinConfidence <= 0 {
		g.Go(func() error {
			var err error
			eventList, err = r.eventCandidates(gctx, scope, sq, topK)
			return err
		})
	}
	if len(vec) > 0 {
		g.Go(func() error {
			var err error
			vectorList, err = r.vectorCandidates(gctx, scope, sq, vec)
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return Result{}, err
	}
	for _, l := range [][]Candidate{factList, eventList, vectorList, graphList} {
		if len(l) > 0 {
			lists = append(lists, l)
		}
	}
	// An explicit valid_at already pins the time; otherwise a window the query
	// names becomes one more ranked list.
	if q.ValidAt == nil {
		if window, ok := ParseTimeRange(q.Text, r.now()); ok {
			if tl := temporalCandidates(window, lists...); len(tl) > 0 {
				lists = append(lists, tl)
			}
		}
	}

	fused := Fuse(pol.Retrieval.RRFK, lists...)
	fused = FilterTemporal(fused, q.ValidAt)
	fused = FilterKinds(fused, q.Kinds)
	fused = FilterTags(fused, q.Tags)
	picked := MMR(fused, topK, pol.Retrieval.MMRLambda)
	if rp := pol.Retrieval.Rerank; rp != nil && rp.Enabled {
		var code string
		picked, code = r.rerank(ctx, q.Text, fused, *rp, pol.Retrieval.MMRLambda, topK)
		if code != "" {
			res.Degraded = append(res.Degraded, code)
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
			ValidFrom:  c.ValidFrom,
			ValidTo:    c.ValidTo,
			Provenance: c.Provenance,
			SessionID:  c.SessionID,
			Sources:    strings.Split(c.Source, "+"),
		})
	}
	return res, nil
}
