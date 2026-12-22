package assemble

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func prefixText(blocks []Block) string {
	var b strings.Builder
	for _, blk := range blocks {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(blk.Content)
	}
	return b.String()
}

// TestPrefixStability20Turns is the provider-free prefix proxy: blocks [1]-[6]
// must stay an append-only byte prefix while facts change every turn.
func TestPrefixStability20Turns(t *testing.T) {
	pol := testPolicy(28000)
	skills := []Skill{{ID: "s1", Name: "go", Description: "write Go"}}
	proc := &Procedure{ID: "p1", Name: "review", Goal: "review code", Steps: []string{"read", "test"}}
	var history []Turn
	prev := ""
	pairs, stable := 0, 0

	for turn := 0; turn < 20; turn++ {
		in := Input{
			System:      "You are a careful memory hub assistant.",
			Skills:      skills,
			Procedure:   proc,
			Profile:     "profile fixed across turns",
			Facts:       []Fact{{ID: "f" + itoa(turn), Kind: "fact", Content: "fact-" + itoa(turn) + " only for this turn", Provenance: "e1"}},
			History:     append([]Turn(nil), history...),
			UserMessage: "question " + itoa(turn),
			Policy:      pol,
		}
		res := Build(in)
		prefix := prefixText(res.Blocks[:6])

		for i := 0; i < 6; i++ {
			if strings.Contains(res.Blocks[i].Content, "fact-"+itoa(turn)) {
				t.Fatalf("turn %d: fact leaked into block %s", turn, res.Blocks[i].ID)
			}
		}

		if prev != "" {
			pairs++
			if strings.HasPrefix(prefix, prev) {
				stable++
			}
		}
		prev = prefix
		history = append(history,
			Turn{Role: "user", Content: "question " + itoa(turn)},
			Turn{Role: "assistant", Content: "answer " + itoa(turn)},
		)
	}

	ratio := float64(stable) / float64(pairs)
	t.Logf("proxy_ratio=%.3f pairs=%d prefix_hash_prefix=%.12s", ratio, pairs, sha12(prev))
	if ratio < 0.90 {
		t.Fatalf("proxy ratio %.3f < 0.90: prefix is not append-only", ratio)
	}
}

func sha12(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:12]
}
