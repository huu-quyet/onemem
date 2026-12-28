package main

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/domain/tokens"
	"github.com/huu-quyet/onemem/tools/memeval/loaders"
)

// recalled is the memory text one system hands to the answer model.
type recalled struct {
	Text string
	// Returned holds content digests in rank order.
	Returned []string
	// Truncated says the system had more history than it could hand over.
	Truncated bool
	Degraded  []string
}

// memorySystem is one competitor in a qa run. A fresh value serves one haystack:
// Ingest stores it, Recall answers any number of questions, Reset releases it.
// Recall must be safe for concurrent use.
type memorySystem interface {
	Ingest(ctx context.Context, group runGroup) error
	Recall(ctx context.Context, question string) (recalled, error)
	Reset(ctx context.Context) error
}

// dateSessions gives the sessions of an undated haystack one day each, in order,
// and returns how many it dated. Without it an update and the value it replaced
// would share a day, which no real history does.
func dateSessions(ds *Dataset) int {
	dated := 0
	fill := func(sessions []loaders.Session) {
		for _, s := range sessions {
			if s.Date != "" {
				return
			}
		}
		for i := range sessions {
			sessions[i].Date = time.Date(2024, 1, 1+i, 9, 0, 0, 0, time.UTC).Format(time.RFC3339)
			dated++
		}
	}
	for _, sessions := range ds.Haystacks {
		fill(sessions)
	}
	for _, inst := range ds.Instances {
		fill(inst.Sessions)
	}
	return dated
}

// readableSessions writes into every turn what the answer model needs and a
// store of bare text would lose: the speaker, and with dates the session date. A
// system with its own field for the time of a turn gets the date there instead.
func readableSessions(sessions []loaders.Session, dates bool) []loaders.Session {
	out := make([]loaders.Session, len(sessions))
	for i, s := range sessions {
		prefix := ""
		if dates && len(s.Date) >= 10 {
			prefix = "[" + s.Date[:10] + "] "
		}
		copied := loaders.Session{ID: s.ID, Date: s.Date}
		for _, t := range s.Turns {
			text := prefix + t.Content
			if t.Speaker != "" {
				text = prefix + t.Speaker + ": " + t.Content
			}
			copied.Turns = append(copied.Turns, loaders.Turn{Role: t.Role, Content: text})
		}
		for _, n := range s.Notes {
			copied.Notes = append(copied.Notes, prefix+n)
		}
		out[i] = copied
	}
	return out
}

// withoutRepeatedNotes drops a note that says what a turn of its session says.
// A control would read that turn twice, while onemem ingests no note when it
// extracts.
func withoutRepeatedNotes(sessions []loaders.Session) []loaders.Session {
	fold := func(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }
	out := slices.Clone(sessions)
	for i, s := range out {
		said := map[string]bool{}
		for _, t := range s.Turns {
			said[fold(t.Content)] = true
		}
		out[i].Notes = slices.DeleteFunc(slices.Clone(s.Notes), func(n string) bool { return said[fold(n)] })
	}
	return out
}

// noMemory answers from nothing. A question it gets right leaked its answer or
// is answerable from general knowledge.
type noMemory struct{}

func (noMemory) Ingest(context.Context, runGroup) error { return nil }
func (noMemory) Recall(context.Context, string) (recalled, error) {
	return recalled{Returned: []string{}}, nil
}
func (noMemory) Reset(context.Context) error { return nil }

// fullContext hands over the whole history, newest part first to survive when it
// is over the limit. It is the ceiling a memory is measured against, at a cost
// no agent pays on every turn.
type fullContext struct {
	limit int
	out   recalled
}

func (f *fullContext) Ingest(_ context.Context, group runGroup) error {
	var lines []string
	for _, s := range group.sessions {
		for _, t := range s.Turns {
			lines = append(lines, t.Role+": "+t.Content)
		}
		lines = append(lines, s.Notes...)
	}
	used, from := 0, len(lines)
	for from > 0 {
		cost := tokens.Estimate(lines[from-1]) + 1
		if used+cost > f.limit {
			break
		}
		used += cost
		from--
	}
	f.out = recalled{Text: strings.Join(lines[from:], "\n"), Truncated: from > 0, Returned: []string{}}
	return nil
}
func (f *fullContext) Recall(context.Context, string) (recalled, error) { return f.out, nil }
func (f *fullContext) Reset(context.Context) error                      { return nil }

// vectorRAG is the baseline a team would write in an afternoon: one vector per
// turn, top-k by cosine, within the same token budget as the memory.
type vectorRAG struct {
	embedder llm.Embedder
	topK     int
	budget   int
	texts    []string
	vecs     [][]float32
}

func (v *vectorRAG) Ingest(ctx context.Context, group runGroup) error {
	for _, s := range group.sessions {
		for _, t := range s.Turns {
			v.texts = append(v.texts, t.Role+": "+t.Content)
		}
		v.texts = append(v.texts, s.Notes...)
	}
	vecs, err := v.embedder.Embed(ctx, llm.KindDocument, v.texts)
	if err != nil {
		return err
	}
	if len(vecs) != len(v.texts) {
		return fmt.Errorf("embedder returned %d vectors for %d turns", len(vecs), len(v.texts))
	}
	v.vecs = vecs
	return nil
}

func (v *vectorRAG) Recall(ctx context.Context, question string) (recalled, error) {
	q, err := v.embedder.Embed(ctx, llm.KindQuery, []string{question})
	if err != nil {
		return recalled{}, err
	}
	if len(q) != 1 {
		return recalled{}, fmt.Errorf("embedder returned %d vectors for one question", len(q))
	}
	order := make([]int, len(v.vecs))
	scores := make([]float64, len(v.vecs))
	for i, vec := range v.vecs {
		order[i], scores[i] = i, cosine(q[0], vec)
	}
	sort.SliceStable(order, func(a, b int) bool { return scores[order[a]] > scores[order[b]] })
	out := recalled{Returned: []string{}}
	var lines []string
	used := 0
	for _, i := range order {
		if len(lines) == v.topK {
			break
		}
		cost := tokens.Estimate(v.texts[i]) + 1
		if used+cost > v.budget {
			continue
		}
		used += cost
		lines = append(lines, v.texts[i])
		out.Returned = append(out.Returned, contentDigest(v.texts[i]))
	}
	out.Text = strings.Join(lines, "\n")
	return out, nil
}
func (v *vectorRAG) Reset(context.Context) error { return nil }

func estimateTokens(text string) int {
	if text == "" {
		return 0
	}
	return tokens.Estimate(text)
}

func cosine(a, b []float32) float64 {
	var dot, na, nb float64
	for i := range min(len(a), len(b)) {
		x, y := float64(a[i]), float64(b[i])
		dot, na, nb = dot+x*y, na+x*x, nb+y*y
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / math.Sqrt(na*nb)
}

// oneMem runs the real server over HTTP with the production write path and the
// default recall request, so nothing here is tuned for the benchmark.
type oneMem struct {
	runner *runner
	topK   int
	budget int
	stats  func(extractionStats)
	hub    *hub
}

func (o *oneMem) Ingest(ctx context.Context, group runGroup) error {
	h, err := o.runner.startHub(ctx, group.key, 1)
	if err != nil {
		return err
	}
	o.hub, h.realDates = h, true
	if err := ingestGroup(ctx, h, group, map[string]string{}, !o.runner.opt.Extract); err != nil {
		return err
	}
	if o.runner.opt.Extract {
		stats, err := o.runner.extractGroup(ctx, h, group)
		o.stats(stats)
		if err != nil {
			return err
		}
	}
	if o.runner.opt.Models.Embedder != nil {
		if _, err := o.runner.embedGroup(ctx, h); err != nil {
			return err
		}
	}
	return nil
}

func (o *oneMem) Recall(ctx context.Context, question string) (recalled, error) {
	resp, err := o.hub.recallRequest(ctx, map[string]any{
		"query": question, "budget_tokens": o.budget, "include_context": true, "top_k": o.topK,
	})
	if err != nil {
		return recalled{}, err
	}
	out := recalled{Text: resp.Context.Rendered, Returned: []string{}, Degraded: resp.Degraded}
	for _, item := range resp.Items {
		out.Returned = append(out.Returned, contentDigest(item.Content))
	}
	if len(resp.Items) == 0 {
		out.Text = ""
	}
	return out, nil
}

func (o *oneMem) Reset(ctx context.Context) error {
	if o.hub == nil {
		return nil
	}
	return o.hub.close(ctx)
}
