package assemble

import (
	"testing"
)

func hintInput(turn int, profile, summary string) Input {
	return Input{
		System:      "You are a careful memory hub assistant.",
		Skills:      []Skill{{ID: "s1", Name: "go", Description: "write Go"}},
		Procedure:   &Procedure{ID: "p1", Name: "review", Goal: "review code", Steps: []string{"read", "test"}},
		Profile:     profile,
		Summary:     summary,
		Facts:       []Fact{{ID: "f" + itoa(turn), Kind: "fact", Content: "fact-" + itoa(turn), Provenance: "e1"}},
		History:     []Turn{{Role: "user", Content: "question " + itoa(turn)}},
		UserMessage: "question " + itoa(turn),
		Policy:      testPolicy(28000),
	}
}

// The prefix hash must not move while only facts, history and the user message
// change, and must move when a stable block changes.
func TestHintPrefixHashStability(t *testing.T) {
	base := Build(hintInput(0, "profile", "summary")).Hint()
	if base == nil || base.PrefixHash == "" {
		t.Fatalf("expected a hint, got %+v", base)
	}
	for turn := 1; turn < 5; turn++ {
		got := Build(hintInput(turn, "profile", "summary")).Hint()
		if got.PrefixHash != base.PrefixHash {
			t.Fatalf("turn %d: prefix hash changed while only volatile blocks changed", turn)
		}
		if got.StableTokens != base.StableTokens {
			t.Fatalf("turn %d: stable tokens %d != %d", turn, got.StableTokens, base.StableTokens)
		}
	}
	if Build(hintInput(0, "another profile", "summary")).Hint().PrefixHash == base.PrefixHash {
		t.Fatal("profile change must change the prefix hash")
	}
	if Build(hintInput(0, "profile", "new summary")).Hint().PrefixHash == base.PrefixHash {
		t.Fatal("summary change must change the prefix hash")
	}
}

func TestHintBoundaryExcludesVolatileBlocks(t *testing.T) {
	h := Build(hintInput(3, "profile", "summary")).Hint()
	if h.VolatileFrom != BlockHistory {
		t.Fatalf("volatile_from = %q, want history", h.VolatileFrom)
	}
	for _, id := range h.StableBlocks {
		switch id {
		case BlockHistory, BlockFacts, BlockUser:
			t.Fatalf("volatile block %q listed as stable", id)
		}
	}
	want := []BlockID{BlockSystem, BlockSkills, BlockProcedures, BlockProfile, BlockSummary}
	if len(h.StableBlocks) != len(want) {
		t.Fatalf("stable blocks = %v, want %v", h.StableBlocks, want)
	}
	for i := range want {
		if h.StableBlocks[i] != want[i] {
			t.Fatalf("stable blocks = %v, want %v", h.StableBlocks, want)
		}
	}
}

// The hash covers exactly the bytes that open the rendered context.
func TestHintMatchesRenderedPrefix(t *testing.T) {
	res := Build(hintInput(2, "profile", "summary"))
	h := res.Hint()
	var stable []Block
	for _, b := range res.Blocks {
		if isStable(b.ID) {
			stable = append(stable, b)
		}
	}
	prefix := prefixText(stable)
	if got := sha12(prefix); got[:12] != h.PrefixHash[:12] {
		t.Fatalf("hash %s does not cover the rendered stable prefix %s", h.PrefixHash, got)
	}
	if len(res.Rendered) < len(prefix) || res.Rendered[:len(prefix)] != prefix {
		t.Fatal("stable prefix is not the leading part of Rendered")
	}
}

func TestHintNilWhenNothingStable(t *testing.T) {
	in := Input{Facts: []Fact{{ID: "f", Kind: "fact", Content: "only a fact", Provenance: "e"}}, Policy: testPolicy(28000)}
	if h := Build(in).Hint(); h != nil {
		t.Fatalf("expected nil hint, got %+v", h)
	}
}
