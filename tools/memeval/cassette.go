package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sync"

	"github.com/huu-quyet/onemem/internal/domain/llm"
)

// A cassette records every model answer of a run so the run can be replayed
// without the model servers: same inputs, same answers, same numbers. It is how
// a before/after comparison isolates a code change from model drift and from
// GPU nondeterminism, and how CI can re-run a model-backed evaluation for free.
// ontology-anything ships the same idea for its extraction evals.
//
// The file is JSON lines. The first line is a header naming the models; every
// other line is one answer keyed by a hash of the capability, model and request.
// Replay never calls a model: a request the cassette does not hold fails the
// call, so a replay that silently fell back to a live model cannot happen.

const (
	cassetteOff    = ""
	cassetteRecord = "record"
	cassetteReplay = "replay"
	// cassetteResume continues an interrupted recording: held answers are
	// reused, the rest are asked and appended.
	cassetteResume = "resume"
)

// errCassetteMiss is returned on replay when a request was never recorded.
var errCassetteMiss = errors.New("cassette: request not recorded")

type cassetteHeader struct {
	Type        string `json:"type"` // "header"
	EmbedModel  string `json:"embed_model,omitempty"`
	EmbedDim    int    `json:"embed_dim,omitempty"`
	RerankModel string `json:"rerank_model,omitempty"`
	ChatModel   string `json:"chat_model,omitempty"`
}

type cassetteEntry struct {
	Type string          `json:"type"` // embed | rerank | chat
	Key  string          `json:"key"`
	Resp json.RawMessage `json:"resp"`
}

// cassette holds the recorded answers and, when recording, the open file.
type cassette struct {
	mu      sync.Mutex
	mode    string
	header  cassetteHeader
	entries map[string]json.RawMessage
	out     *os.File
	w       *bufio.Writer
}

// openCassette loads a cassette for replay or creates one for recording.
func openCassette(path, mode string) (*cassette, error) {
	c := &cassette{mode: mode, entries: map[string]json.RawMessage{}}
	switch mode {
	case cassetteReplay, cassetteResume:
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 64<<20)
		first := true
		for sc.Scan() {
			if first {
				first = false
				if err := json.Unmarshal(sc.Bytes(), &c.header); err != nil || c.header.Type != "header" {
					return nil, fmt.Errorf("cassette %s: first line is not a header", path)
				}
				continue
			}
			var e cassetteEntry
			if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
				return nil, fmt.Errorf("cassette %s: %w", path, err)
			}
			c.entries[e.Key] = e.Resp
		}
		if err := sc.Err(); err != nil || mode == cassetteReplay {
			return c, err
		}
		out, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return nil, err
		}
		c.out, c.w = out, bufio.NewWriter(out)
		return c, nil
	case cassetteRecord:
		f, err := os.Create(path)
		if err != nil {
			return nil, err
		}
		c.out, c.w = f, bufio.NewWriter(f)
		return c, nil
	default:
		return nil, fmt.Errorf("cassette mode must be record, resume or replay, got %q", mode)
	}
}

// writeHeader records the model names; it is called once before any answer.
func (c *cassette) writeHeader(h cassetteHeader) error {
	h.Type = "header"
	if c.mode == cassetteResume {
		if h != c.header {
			return errors.New("cassette: recorded with other models; start a new one")
		}
		return nil
	}
	c.header = h
	return c.writeLine(h)
}

func (c *cassette) writeLine(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if _, err := c.w.Write(append(raw, '\n')); err != nil {
		return err
	}
	return nil
}

// Close flushes a recording.
func (c *cassette) Close() error {
	if c.out == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.w.Flush(); err != nil {
		_ = c.out.Close()
		return err
	}
	return c.out.Close()
}

var uuidText = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// cassetteKey hashes one request. Every run gives its rows new ids, and a prompt
// quotes them, so an id counts only as "the first one mentioned", "the second
// one" and so on.
func cassetteKey(kind, model string, req any) string {
	raw, _ := json.Marshal(req)
	seen := map[string]string{}
	raw = uuidText.ReplaceAllFunc(raw, func(id []byte) []byte {
		name, ok := seen[string(id)]
		if !ok {
			name = fmt.Sprintf("id-%d", len(seen))
			seen[string(id)] = name
		}
		return []byte(name)
	})
	sum := sha256.Sum256(append([]byte(kind+"\x00"+model+"\x00"), raw...))
	return hex.EncodeToString(sum[:])
}

func (c *cassette) held(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.entries[key]
	return ok
}

// do answers one request: from the cassette on replay, from live (and then
// recorded) otherwise. out must be a pointer to the response type.
func (c *cassette) do(kind, model string, req any, out any, live func() (any, error)) error {
	key := cassetteKey(kind, model, req)
	c.mu.Lock()
	raw, ok := c.entries[key]
	c.mu.Unlock()
	if ok {
		return json.Unmarshal(raw, out)
	}
	if c.mode == cassetteReplay {
		return fmt.Errorf("%w (%s)", errCassetteMiss, kind)
	}
	resp, err := live()
	if err != nil {
		// Failures are not recorded: a replay should not freeze an outage.
		return err
	}
	raw, err = json.Marshal(resp)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, dup := c.entries[key]; !dup {
		c.entries[key] = raw
		if err := c.writeLine(cassetteEntry{Type: kind, Key: key, Resp: raw}); err != nil {
			return err
		}
	}
	return json.Unmarshal(raw, out)
}

type cassetteEmbedder struct {
	c     *cassette
	inner llm.Embedder // nil on replay
	model string
	dim   int
}

func (e cassetteEmbedder) Model() string { return e.model }
func (e cassetteEmbedder) Dim() int      { return e.dim }
func (e cassetteEmbedder) Embed(ctx context.Context, kind llm.Kind, texts []string) ([][]float32, error) {
	// One entry per text: which texts share a batch depends on timing.
	type request struct {
		Kind llm.Kind `json:"kind"`
		Text string   `json:"text"`
	}
	out := make([][]float32, len(texts))
	var missing []int
	for i, text := range texts {
		if !e.c.held(cassetteKey("embed", e.model, request{kind, text})) {
			missing = append(missing, i)
		}
	}
	fresh := map[int][]float32{}
	if len(missing) > 0 && e.inner != nil {
		ask := make([]string, len(missing))
		for j, i := range missing {
			ask[j] = texts[i]
		}
		vecs, err := e.inner.Embed(ctx, kind, ask)
		if err != nil {
			return nil, err
		}
		if len(vecs) != len(ask) {
			return nil, fmt.Errorf("embedder returned %d vectors for %d texts", len(vecs), len(ask))
		}
		for j, i := range missing {
			fresh[i] = vecs[j]
		}
	}
	for i, text := range texts {
		if err := e.c.do("embed", e.model, request{kind, text}, &out[i], func() (any, error) {
			if v, ok := fresh[i]; ok {
				return v, nil
			}
			return nil, errCassetteMiss
		}); err != nil {
			return nil, err
		}
	}
	return out, nil
}

type cassetteReranker struct {
	c     *cassette
	inner llm.Reranker
	model string
}

func (r cassetteReranker) Model() string { return r.model }
func (r cassetteReranker) Rerank(ctx context.Context, query string, docs []string) ([]float64, error) {
	var out []float64
	err := r.c.do("rerank", r.model, struct {
		Query string   `json:"query"`
		Docs  []string `json:"docs"`
	}{query, docs}, &out, func() (any, error) { return r.inner.Rerank(ctx, query, docs) })
	return out, err
}

type cassetteChatter struct {
	c     *cassette
	inner llm.Chatter
	model string
}

func (ch cassetteChatter) Model() string { return ch.model }
func (ch cassetteChatter) Chat(ctx context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	var out llm.ChatResponse
	err := ch.c.do("chat", ch.model, req, &out, func() (any, error) { return ch.inner.Chat(ctx, req) })
	return out, err
}

// recordModels wraps live models so every answer lands in the cassette.
func recordModels(c *cassette, m evalModels) (evalModels, error) {
	var h cassetteHeader
	out := evalModels{}
	if m.Embedder != nil {
		h.EmbedModel, h.EmbedDim = m.Embedder.Model(), m.Embedder.Dim()
		out.Embedder = cassetteEmbedder{c: c, inner: m.Embedder, model: h.EmbedModel, dim: h.EmbedDim}
	}
	if m.Reranker != nil {
		h.RerankModel = m.Reranker.Model()
		out.Reranker = cassetteReranker{c: c, inner: m.Reranker, model: h.RerankModel}
	}
	if m.Chatter != nil {
		h.ChatModel = m.Chatter.Model()
		out.Chatter = cassetteChatter{c: c, inner: m.Chatter, model: h.ChatModel}
	}
	return out, c.writeHeader(h)
}

// replayModels builds the requested capabilities from a cassette alone. A
// capability the run needs but the cassette never recorded is an error.
func replayModels(c *cassette, need modelNeeds) (evalModels, error) {
	var out evalModels
	h := c.header
	if need.Embed {
		if h.EmbedModel == "" || h.EmbedDim <= 0 {
			return out, errors.New("cassette has no embedding model; record it with -embed")
		}
		out.Embedder = cassetteEmbedder{c: c, model: h.EmbedModel, dim: h.EmbedDim}
	}
	if need.Rerank {
		if h.RerankModel == "" {
			return out, errors.New("cassette has no rerank model; record it with -rerank")
		}
		out.Reranker = cassetteReranker{c: c, model: h.RerankModel}
	}
	if need.Chat {
		if h.ChatModel == "" {
			return out, errors.New("cassette has no chat model; record it with -extract or -judge model")
		}
		out.Chatter = cassetteChatter{c: c, model: h.ChatModel}
	}
	return out, nil
}
