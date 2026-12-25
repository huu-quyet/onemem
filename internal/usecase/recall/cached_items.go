package recall

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"runtime/debug"
	"slices"
	"strconv"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/domain/tokens"
	"github.com/huu-quyet/onemem/internal/usecase/assemble"
	"github.com/huu-quyet/onemem/internal/usecase/retrieve"
)

// Caches are the layers recall reuses between requests. Each is optional.
// Entries are stamped with the epoch that produced them, so a write turns every
// older entry into a miss.
type Caches struct {
	// Cold is C2: rendered skill, procedure and profile blocks.
	Cold ColdCache
	// Items is C3: the fused items of one exact query.
	Items EpochCache
	// Embeddings is C5: query vectors.
	Embeddings EmbeddingCache
	// Semantic is C6: longer-lived results, used only by tenants that opt in.
	Semantic EpochCache
}

type ColdCache interface {
	Render(ctx context.Context, key string, render func(context.Context) ([]assemble.Block, error)) (blocks []assemble.Block, hit bool, err error)
}

type EmbeddingCache interface {
	Wrap(emb llm.Embedder, tenant string, indexVersion int64) llm.Embedder
}

// EpochCache holds payloads that are valid only in the hot epoch they were
// computed in.
type EpochCache interface {
	Get(ctx context.Context, key string, epochHot int64) ([]byte, bool)
	Put(ctx context.Context, key string, epochHot int64, payload []byte)
}

// fusedItems is the C3 and C6 payload. The profile is read separately and never
// cached here.
type fusedItems struct {
	Items    []Item   `json:"items"`
	Degraded []string `json:"degraded,omitempty"`
	// transient marks a result that lacks a source which may be back a moment
	// later. It answers this request and is not cached.
	transient bool
}

// layer names the cache that answered; empty means retrieval ran.
type layer string

const (
	layerCold     layer = "c2"
	layerItems    layer = "c3"
	layerSemantic layer = "c6"
)

func (s *Service) semanticOn(pol policy.Policy) bool {
	return s.Caches.Semantic != nil && pol.Retrieval.C6 != nil && pol.Retrieval.C6.Enabled
}

func (s *Service) cacheStatus(from layer, pol policy.Policy) (retrieval, semantic string) {
	retrieval = CacheOff
	switch {
	case from == layerItems:
		retrieval = CacheHit
	case s.Caches.Items != nil:
		retrieval = CacheMiss
	}
	if s.semanticOn(pol) {
		semantic = CacheMiss
		if from == layerSemantic {
			semantic = CacheHit
		}
	}
	return retrieval, semantic
}

func (s *Service) observeHit(from layer) {
	if from != "" && s.OnCacheHit != nil {
		s.OnCacheHit(string(from))
	}
}

// items returns the fused items, from C6 or C3 when the hot epoch still
// matches. C6 is read first because it outlives C3. Both are keyed on the query
// the caller sent, so a hit never pays for a rewrite.
//
// The first answer does not depend on the session, so sessions share it. When it
// spends places on turns the caller's history already carries, it is computed
// again with those turns last, for this session alone.
func (s *Service) items(ctx context.Context, snap snapshot, p plan) (fusedItems, layer, error) {
	got, from, err := s.itemsFor(ctx, snap, p)
	session := snap.scope.SessionID
	if err != nil || session == "" || !slices.ContainsFunc(got.Items, func(it Item) bool { return it.SessionID == session }) {
		return got, from, err
	}
	p.query.CurrentSession = session
	p.filters += ";s=" + session
	return s.itemsFor(ctx, snap, p)
}

func (s *Service) itemsFor(ctx context.Context, snap snapshot, p plan) (fusedItems, layer, error) {
	scope := snap.scope
	hash, filters := queryHash(p.query.Text), p.filters
	if p.query.Journal() {
		// A new turn moves no epoch, yet it can be the answer.
		filters += ";j=" + strconv.FormatInt(snap.journal, 10)
	}
	if _, named := retrieve.ParseTimeRange(p.query.Text, s.localNow()); named && p.query.ValidAt == nil {
		// "yesterday" is another day tomorrow, and in another time zone.
		filters += ";d=" + s.localNow().Format("2006-01-02Z07:00")
	}
	key := domain.RetrievalCacheKey(scope, hash, snap.indexVersion, filters, snap.policy.Version)
	semanticKey := domain.SemanticCacheKey(scope, hash, snap.indexVersion, filters, snap.policy.Version)
	var short, long EpochCache
	if snap.versioned {
		short = s.Caches.Items
		if s.semanticOn(snap.policy.Policy) {
			long = s.Caches.Semantic
		}
	}
	if got, ok := cachedItems(ctx, long, semanticKey, snap.epochHot); ok {
		return got, layerSemantic, nil
	}
	if got, ok := cachedItems(ctx, short, key, snap.epochHot); ok {
		return got, layerItems, nil
	}
	compute := func(ctx context.Context) (fusedItems, error) {
		// The computation this request just missed may have ended since.
		if got, ok := cachedItems(ctx, short, key, snap.epochHot); ok {
			return got, nil
		}
		got, err := s.retrieve(ctx, snap, p)
		if err == nil {
			storeItems(ctx, short, key, snap.epochHot, got)
		}
		return got, err
	}
	var got fusedItems
	var err error
	if snap.versioned {
		// The epoch is part of the flight key: a request that saw a newer write
		// must not join a computation started before it.
		got, err = s.shared(ctx, key+"\x00e:"+strconv.FormatInt(snap.epochHot, 10), compute)
	} else {
		got, err = compute(ctx)
	}
	if err != nil {
		return fusedItems{}, "", err
	}
	storeItems(ctx, long, semanticKey, snap.epochHot, got)
	return got, "", nil
}

// localNow is the clock in the caller's time zone.
func (s *Service) localNow() time.Time {
	if s.Location == nil {
		return s.now().UTC()
	}
	return s.now().In(s.Location)
}

func cachedItems(ctx context.Context, c EpochCache, key string, epochHot int64) (fusedItems, bool) {
	var got fusedItems
	if c == nil {
		return got, false
	}
	payload, ok := c.Get(ctx, key, epochHot)
	if !ok || json.Unmarshal(payload, &got) != nil {
		return fusedItems{}, false
	}
	return got, true
}

func storeItems(ctx context.Context, c EpochCache, key string, epochHot int64, got fusedItems) {
	if c == nil || got.transient {
		return
	}
	if payload, err := json.Marshal(got); err == nil {
		c.Put(ctx, key, epochHot, payload)
	}
}

// sharedLimit bounds a computation that outlives the request that started it.
const sharedLimit = 30 * time.Second

// shared lets identical requests in flight wait for one computation. It does not
// end with the request that started it, because others may be waiting; each of
// them still leaves when its own context ends.
func (s *Service) shared(ctx context.Context, key string, compute func(context.Context) (fusedItems, error)) (fusedItems, error) {
	flight := s.flights.DoChan(key, func() (res any, err error) {
		// singleflight raises a panic in a goroutine of its own, where no
		// handler could recover it.
		defer func() {
			if p := recover(); p != nil {
				slog.Error("recall panicked", "panic", p, "stack", string(debug.Stack()))
				err = errors.New("recall: internal error")
			}
		}()
		work, cancel := context.WithTimeout(context.WithoutCancel(ctx), sharedLimit)
		defer cancel()
		return compute(work)
	})
	select {
	case <-ctx.Done():
		return fusedItems{}, ctx.Err()
	case res := <-flight:
		if res.Err != nil {
			return fusedItems{}, res.Err
		}
		return res.Val.(fusedItems), nil
	}
}

// retrieve runs the retrieval pipeline. It only runs on a cache miss, so a
// cached answer never charges the rewrite budget.
func (s *Service) retrieve(ctx context.Context, snap snapshot, p plan) (fusedItems, error) {
	var got fusedItems
	if !p.stored {
		return got, nil
	}
	q := p.query
	var rewriteCode string
	if s.Rewriter != nil {
		w := snap.rewritten
		w.once.Do(func() {
			w.text, w.code = s.Rewriter.Rewrite(ctx, snap.scope.TenantID, q.Text, snap.policy.Policy.Retrieval.Rewrite)
		})
		q.Text, rewriteCode = w.text, w.code
	}
	retriever := s.Retriever
	retriever.Embedder = snap.embedder
	if retriever.Now == nil {
		retriever.Now = s.localNow
	}
	res, err := retriever.Recall(ctx, snap.scope, q, snap.policy.Policy)
	if err != nil {
		return got, err
	}
	got.Degraded, got.transient = res.Degraded, res.Transient
	if rewriteCode != "" {
		got.Degraded, got.transient = append(got.Degraded, rewriteCode), true
	}
	for _, it := range res.Items {
		got.Items = append(got.Items, Item{
			ID: it.ID, Kind: it.Kind, Content: it.Content, Score: it.Score, Confidence: it.Confidence,
			ValidFrom: it.ValidFrom, ValidTo: it.ValidTo, EventIDs: it.Provenance, Tokens: tokens.Estimate(it.Content),
			Status: it.Status, Sources: it.Sources, SessionID: it.SessionID,
		})
	}
	return got, nil
}
