package recall

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/usecase/assemble"
	"github.com/huu-quyet/onemem/internal/usecase/memory"
	"github.com/huu-quyet/onemem/internal/usecase/retrieve"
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
// The request budget is the total the blocks split.
func (s *Service) render(ctx context.Context, snap snapshot, budget int, habits, facts []Item, profile domain.Profile, selection memory.Selection) *Context {
	in := assemble.Input{
		Facts:     packFacts(slices.Concat(habits, facts), snap.scope.SessionID),
		Profile:   profile.Rendered,
		Skills:    selection.Skills,
		Procedure: selection.Procedure,
		Policy:    snap.policy.Policy,
		Location:  s.Location,
	}
	in.Policy.Context.MaxInputTokens = budget
	// Habits share the facts block without using up its top_k.
	if in.Policy.Retrieval.TopK > 0 {
		in.Policy.Retrieval.TopK += len(habits)
	}
	cold, from := s.coldBlocks(ctx, snap, budget, profile.ID, in)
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
func (s *Service) coldBlocks(ctx context.Context, snap snapshot, budget int, profileID string, in assemble.Input) ([]assemble.Block, layer) {
	if s.Caches.Cold != nil && snap.versioned {
		key := domain.ColdCacheKey(snap.scope, snap.epochCold, selectionKey(in, profileID), budget, snap.policy.Version)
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

// maxTurnRunes bounds one raw turn in the context: a pasted log must not take
// the place of every other memory.
const maxTurnRunes = 1200

// packFacts keeps the order the caller sees. A raw turn of the current session
// stays out, because the history already carries it. One from another session is
// often the only copy of what was said: extraction may be off, late, or have
// judged it not worth a fact. A proposed decision stays out: injected text reads
// as settled, and nobody has settled it.
func packFacts(items []Item, sessionID string) []assemble.Fact {
	out := make([]assemble.Fact, 0, len(items))
	for _, it := range items {
		turn := slices.Contains(it.Sources, retrieve.SourceJournal)
		if turn && it.SessionID != "" && it.SessionID == sessionID || it.Status == domain.DecisionProposed {
			continue
		}
		content := it.Content
		if runes := []rune(content); turn && len(runes) > maxTurnRunes {
			content = string(runes[:maxTurnRunes]) + "…"
		}
		out = append(out, assemble.Fact{
			ID: it.ID, Kind: it.Kind, Content: content, Provenance: strings.Join(it.EventIDs, ","),
			Confidence: it.Confidence, Score: it.Score, ValidFrom: it.ValidFrom, ValidTo: it.ValidTo,
		})
	}
	return out
}

// selectionKey names the profile, skills and procedure being rendered. Every
// version is its own row, so the ids are enough. A request may leave the profile
// out, and must not leave that render to one that wants it.
func selectionKey(in assemble.Input, profileID string) string {
	if len(in.Skills) == 0 && in.Procedure == nil && profileID == "" {
		return ""
	}
	h := sha256.New()
	fmt.Fprintf(h, "u:%s\n", profileID)
	for _, skill := range in.Skills {
		fmt.Fprintf(h, "s:%s\n", skill.ID)
	}
	if p := in.Procedure; p != nil {
		fmt.Fprintf(h, "p:%s\n", p.ID)
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}
