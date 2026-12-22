// Package recall answers one recall request: it validates it against the tenant
// policy, serves or fills the caches, runs retrieval, selects skills and a
// procedure, and renders the prompt blocks. It never calls a chat model unless
// the policy turned query rewrite on.
package recall

import (
	"context"
	"slices"
	"strconv"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/domain/tokens"
	"github.com/huu-quyet/onemem/internal/usecase/memory"
	"github.com/huu-quyet/onemem/internal/usecase/retrieve"
)

// Store is what recall reads.
type Store interface {
	retrieve.Store
	memory.RegistryStore
	Epochs(ctx context.Context, s domain.Scope) (cold, hot int64, err error)
	ActiveProfile(ctx context.Context, s domain.Scope) (domain.Profile, bool, error)
	RecentQueries(ctx context.Context, s domain.Scope, excludeSessionID string, limit int) ([]domain.QuerySample, error)
}

// Service answers recall requests. The exported fields are set once at startup.
type Service struct {
	Store     Store
	Retriever retrieve.Retriever
	// Rewriter is optional; the policy and its daily budget decide per request.
	Rewriter *retrieve.Rewriter
	Caches   Caches
	// OnCacheHit observes a hit by layer name; nil observes nothing.
	OnCacheHit func(layer string)

	flights singleflight.Group
}

// Status of one cache layer for a request.
const (
	CacheOff  = "off"
	CacheHit  = "hit"
	CacheMiss = "miss"
)

// Result is the answer to one request.
type Result struct {
	Items []Item
	// Context is nil unless the request asked for it.
	Context *Context
	// Retrieval is the C3 status; Semantic is the C6 status, empty while the
	// tenant has not opted in.
	Retrieval string
	Semantic  string
	EpochHot  int64
	Degraded  []string
}

// Item is one recalled memory. The JSON names are the cache format.
type Item struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind"`
	Content    string     `json:"content"`
	Score      float64    `json:"score"`
	Confidence float64    `json:"confidence"`
	ValidFrom  time.Time  `json:"valid_from,omitzero"`
	ValidTo    *time.Time `json:"valid_to,omitempty"`
	EventIDs   []string   `json:"event_ids,omitempty"`
	Tokens     int        `json:"tokens"`
}

// snapshot is the state every part of one request must agree on.
type snapshot struct {
	scope               domain.Scope
	policy              policy.Resolved
	epochCold, epochHot int64
	indexVersion        string
	// embedder is shared by retrieval and registry selection, so a request pays
	// for at most one query embedding. Nil without an embedding model.
	embedder llm.Embedder
}

// Recall answers one request. An error for which IsInvalidRequest holds is the
// caller's; any other is a store failure. Model failures only degrade.
func (s *Service) Recall(ctx context.Context, scope domain.Scope, req Request, resolved policy.Resolved) (Result, error) {
	p, err := newPlan(req, scope, resolved.Policy)
	if err != nil {
		return Result{}, err
	}
	snap := s.snapshot(ctx, scope, resolved)
	out := Result{Items: []Item{}, EpochHot: snap.epochHot}

	facts, from, err := s.items(ctx, snap, p)
	if err != nil {
		return Result{}, err
	}
	s.observeHit(from)
	out.Retrieval, out.Semantic = s.cacheStatus(from, resolved.Policy)
	out.Degraded = append(out.Degraded, facts.Degraded...)

	profileText := ""
	if p.profile {
		profile, ok, err := s.Store.ActiveProfile(ctx, scope)
		if err != nil {
			return Result{}, err
		}
		if ok {
			profileText = profile.Rendered
			out.Items = append(out.Items, Item{
				ID: profile.ID, Kind: "profile", Content: profile.Rendered, Score: 1, Confidence: 1,
				EventIDs: profile.SourceEventIDs, Tokens: profile.TokenCount,
			})
		}
	}
	out.Items = append(out.Items, facts.Items...)

	// The registry is read on every recall that asks for it or renders context:
	// the injected blocks must describe the rows active right now.
	var selection memory.Selection
	if p.withContext || p.skills || p.procedure {
		selection, err = memory.Registry{Store: s.Store, Embedder: snap.embedder}.Select(ctx, scope, p.query.Text, resolved.Policy)
		if err != nil {
			return Result{}, err
		}
		for _, code := range selection.Degraded {
			if !slices.Contains(out.Degraded, code) {
				out.Degraded = append(out.Degraded, code)
			}
		}
	}
	out.Items = append(out.Items, registryItems(p, selection)...)

	if p.withContext {
		var packed []Item
		if p.facts {
			packed = facts.Items
		}
		out.Context = s.render(ctx, snap, p.budget, packed, profileText, selection)
	}
	return out, nil
}

// snapshot reads the versions the caches depend on. A failed read leaves zero:
// recall still answers, from entries of epoch zero or from the store.
func (s *Service) snapshot(ctx context.Context, scope domain.Scope, resolved policy.Resolved) snapshot {
	snap := snapshot{scope: scope, policy: resolved, indexVersion: "0"}
	if cold, hot, err := s.Store.Epochs(ctx, scope); err == nil {
		snap.epochCold, snap.epochHot = cold, hot
	}
	var version int64
	if meta, err := s.Store.IndexMeta(ctx); err == nil {
		version = meta.Version
		snap.indexVersion = strconv.FormatInt(version, 10)
	}
	if emb := s.Retriever.Embedder; emb != nil {
		if s.Caches.Embeddings != nil {
			emb = s.Caches.Embeddings.Wrap(emb, scope.TenantID, version)
		}
		snap.embedder = llm.NewQueryMemo(emb)
	}
	return snap
}

func registryItems(p plan, selection memory.Selection) []Item {
	var out []Item
	if p.skills {
		for i, skill := range selection.Skills {
			score := 0.0
			if i < len(selection.SkillScores) {
				score = selection.SkillScores[i]
			}
			line := skill.Name + ": " + skill.Description
			out = append(out, Item{ID: skill.ID, Kind: "skill", Content: line, Score: score, Confidence: 1, Tokens: tokens.Estimate(line)})
		}
	}
	if proc := selection.Procedure; p.procedure && proc != nil {
		line := proc.Name + " - " + proc.Goal
		out = append(out, Item{ID: proc.ID, Kind: "procedure", Content: line, Score: selection.ProcedureScore, Confidence: 1, Tokens: tokens.Estimate(line)})
	}
	return out
}
