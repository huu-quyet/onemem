package embedding

import (
	"context"
	"log/slog"

	"github.com/huu-quyet/onemem/internal/domain/llm"
)

// maxFailuresInARow ends a pass when single texts fail one after another: the
// endpoint is then down, and asking for each remaining text would only add load.
const maxFailuresInARow = 3

// outcome of one text. An untried one stays in the queue as it is.
type outcome struct {
	vector []float32
	failed bool
}

// embedAll embeds the texts in one call. When that fails it asks for them one by
// one, so a text the model cannot take does not hold back the others.
func embedAll(ctx context.Context, emb llm.Embedder, texts []string) []outcome {
	out := make([]outcome, len(texts))
	vecs, err := emb.Embed(ctx, llm.KindDocument, texts)
	if err == nil && len(vecs) == len(texts) {
		for i, v := range vecs {
			out[i] = outcome{vector: v, failed: len(v) == 0}
		}
		return out
	}
	if ctx.Err() != nil {
		return out
	}
	slog.Warn("embed batch failed", "rows", len(texts), "err", err)
	if len(texts) == 1 {
		out[0].failed = true
		return out
	}
	inARow := 0
	for i, text := range texts {
		vecs, err := emb.Embed(ctx, llm.KindDocument, []string{text})
		if ctx.Err() != nil {
			return out
		}
		if err == nil && len(vecs) == 1 && len(vecs[0]) > 0 {
			out[i].vector = vecs[0]
			inARow = 0
			continue
		}
		out[i].failed = true
		if inARow++; inARow == maxFailuresInARow {
			break
		}
	}
	return out
}
