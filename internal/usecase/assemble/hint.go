package assemble

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// StableThrough is the last block of the provider-cacheable prefix. Blocks
// [1]-[5] only change on a cold-epoch bump, a profile rewrite or a compaction.
// History ([6]) is deliberately outside it: renderHistory keeps the newest turns
// that fit the budget, so once the budget is full the window slides and the
// start of that block changes every turn.
const StableThrough = BlockSummary

// Hint tells a client where the stable prefix ends. It is provider-neutral: the
// hub never emits provider parameters; a client maps it onto its provider's
// prompt-cache controls.
type Hint struct {
	// StableBlocks lists the non-empty blocks of the stable prefix, in order.
	StableBlocks []BlockID `json:"stable_blocks"`
	// StableTokens is the estimated size of the stable prefix.
	StableTokens int `json:"stable_tokens"`
	// PrefixHash is a 16-hex digest of the rendered stable prefix. A client can
	// compare it between turns to see that the prefix stayed byte-identical.
	PrefixHash string `json:"prefix_hash"`
	// VolatileFrom is the first block that may change between turns.
	VolatileFrom BlockID `json:"volatile_from"`
}

// Hint describes the stable prefix of the assembled blocks. It returns nil when
// the stable blocks are all empty, because there is then nothing to cache.
func (r Result) Hint() *Hint {
	h := Hint{StableBlocks: []BlockID{}, VolatileFrom: nextBlock(StableThrough)}
	var texts []string
	for _, b := range r.Blocks {
		if !isStable(b.ID) || strings.TrimSpace(b.Content) == "" {
			continue
		}
		h.StableBlocks = append(h.StableBlocks, b.ID)
		h.StableTokens += b.Tokens
		texts = append(texts, b.Content)
	}
	if len(texts) == 0 {
		return nil
	}
	// Same joiner as Result.Rendered, so the hash covers exactly the leading
	// bytes of the rendered context that precede the volatile blocks.
	sum := sha256.Sum256([]byte(strings.Join(texts, "\n\n")))
	h.PrefixHash = hex.EncodeToString(sum[:])[:16]
	return &h
}

func isStable(id BlockID) bool {
	for _, o := range Order {
		if o == id {
			return true
		}
		if o == StableThrough {
			return false
		}
	}
	return false
}

func nextBlock(id BlockID) BlockID {
	for i, o := range Order {
		if o == id && i+1 < len(Order) {
			return Order[i+1]
		}
	}
	return ""
}
