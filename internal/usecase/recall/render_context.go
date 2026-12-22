package recall

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/usecase/assemble"
	"github.com/huu-quyet/onemem/internal/usecase/memory"
)

// Context is the prompt text rendered for one request.
type Context struct {
	Rendered string
	Tokens   int
	Blocks   []assemble.Block
	// Hint marks the prefix a model provider can cache; nil when no stable
	// block has content.
	Hint *assemble.Hint
}

// render packs facts, profile, skills and procedure into the fixed block order.
// The request budget is the total the blocks split (context-pipeline.md §3).
func (s *Service) render(ctx context.Context, snap snapshot, budget int, facts []Item, profile string, selection memory.Selection) *Context {
	in := assemble.Input{
		Facts:     packFacts(facts),
		Profile:   profile,
		Skills:    selection.Skills,
		Procedure: selection.Procedure,
		Policy:    snap.policy.Policy,
	}
	in.Policy.Context.MaxInputTokens = budget
	cold, from := s.coldBlocks(ctx, snap, budget, in)
	s.observeHit(from)
	build := assemble.BuildFromCold(cold, in)
	out := &Context{Rendered: build.Rendered, Tokens: build.Tokens, Hint: build.Hint()}
	for _, b := range build.Blocks {
		if b.ID != assemble.BlockSystem && b.ID != assemble.BlockUser {
			out.Blocks = append(out.Blocks, b)
		}
	}
	return out
}

// coldBlocks renders the slowly changing blocks, through C2 when it is on.
func (s *Service) coldBlocks(ctx context.Context, snap snapshot, budget int, in assemble.Input) ([]assemble.Block, layer) {
	if s.Caches.Cold != nil {
		key := domain.ColdCacheKey(snap.scope, snap.epochCold, selectionKey(in), budget, snap.policy.Version)
		blocks, hit, err := s.Caches.Cold.Render(ctx, key, func(context.Context) ([]assemble.Block, error) {
			return assemble.ColdBlocks(in), nil
		})
		switch {
		case err == nil && hit:
			return blocks, layerCold
		case err == nil:
			return blocks, ""
		}
	}
	return assemble.ColdBlocks(in), ""
}

// packFacts keeps the order the caller sees. Journal hits stay out: they are
// evidence for ranking, and the facts block holds durable facts, not raw turns
// the history already carries.
func packFacts(items []Item) []assemble.Fact {
	out := make([]assemble.Fact, 0, len(items))
	for _, it := range items {
		if it.Kind == "event" {
			continue
		}
		out = append(out, assemble.Fact{
			ID: it.ID, Kind: it.Kind, Content: it.Content, Provenance: strings.Join(it.EventIDs, ","),
			Confidence: it.Confidence, Score: it.Score, ValidFrom: it.ValidFrom, ValidTo: it.ValidTo,
		})
	}
	return out
}

// selectionKey names the skills and procedure being rendered. Every version is
// its own row, so the ids are enough.
func selectionKey(in assemble.Input) string {
	if len(in.Skills) == 0 && in.Procedure == nil {
		return ""
	}
	h := sha256.New()
	for _, skill := range in.Skills {
		fmt.Fprintf(h, "s:%s\n", skill.ID)
	}
	if p := in.Procedure; p != nil {
		fmt.Fprintf(h, "p:%s\n", p.ID)
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}
