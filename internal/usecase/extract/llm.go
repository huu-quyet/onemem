package extract

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/huu-quyet/onemem/internal/domain/llm"
)

// Degrade codes the pipeline reports. The model ones come from modelclient so a
// caller can tell a provider outage from a quota stop without parsing strings.
const (
	// DegradedOutputInvalid means the model answered with something that is not
	// the agreed JSON. The window is skipped; the text is never "repaired".
	DegradedOutputInvalid = "extract_output_invalid"
	// DegradedEmbeddingUnavailable means dedupe fell back to text equality.
	DegradedEmbeddingUnavailable = "extract_embedding_unavailable"
	// DegradedPrompt means the window could not be rendered (no usable turns).
	DegradedPrompt = "extract_prompt_unavailable"
	// DegradedBudgetStore means the budget could not be charged, so the model was
	// not called. Ingestion is never blocked by this.
	DegradedBudgetStore = "extract_budget_unavailable"
)

// modelCandidate mirrors the JSON contract in systemPrompt.
type modelCandidate struct {
	Kind           string     `json:"kind"`
	Statement      string     `json:"statement"`
	Subject        string     `json:"subject"`
	Predicate      string     `json:"predicate"`
	Object         string     `json:"object"`
	Confidence     float64    `json:"confidence"`
	Evidence       string     `json:"evidence"`
	SourceTurns    citedTurns `json:"source_turns"`
	SourceEventIDs citedIDs   `json:"source_event_ids"`
}

// citedIDs is the extract-v1 provenance field. The window never sent event ids,
// so a model still emitting it fills it with turn indexes (`[0]`) or labels
// (`["turns"]`). It is read for compatibility: trustedSources keeps only ids
// that were really in the window. A non-string entry is dropped instead of
// rejecting a statement the model did support.
type citedIDs []string

func (c *citedIDs) UnmarshalJSON(raw []byte) error {
	var single string
	if err := json.Unmarshal(raw, &single); err == nil {
		*c = citedIDs{single}
		return nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		// null, a number or an object: no usable claim.
		*c = nil
		return nil
	}
	out := make(citedIDs, 0, len(items))
	for _, item := range items {
		var id string
		if json.Unmarshal(item, &id) == nil {
			out = append(out, id)
		}
	}
	*c = out
	return nil
}

// citedTurns is the extract-v2 provenance claim: the "i" numbers of the turns
// that state the memory. Numbers may arrive as JSON numbers or numeric strings;
// anything else is dropped, and an out-of-range number is ignored by
// trustedSources, never trusted.
type citedTurns []int

func (c *citedTurns) UnmarshalJSON(raw []byte) error {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		// A single value instead of a list.
		items = []json.RawMessage{raw}
	}
	out := make(citedTurns, 0, len(items))
	for _, item := range items {
		var n float64
		if json.Unmarshal(item, &n) == nil {
			if n == float64(int(n)) {
				out = append(out, int(n))
			}
			continue
		}
		var s string
		if json.Unmarshal(item, &s) == nil {
			if v, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
				out = append(out, v)
			}
		}
	}
	*c = out
	return nil
}

type modelResponse struct {
	Candidates []modelCandidate `json:"candidates"`
}

// callModel sends one window and returns its proposals. Every failure is
// reported as a degrade code plus the error; none of them is fatal.
// numbered holds the event id behind each turn number the prompt sent.
func (e *Extractor) callModel(ctx context.Context, prompt string, numbered []string, allowed map[string]struct{}, order []string) ([]Candidate, llm.ChatResponse, []string, error) {
	if e.cfg.Chatter == nil {
		return nil, llm.ChatResponse{}, nil, errors.New("extract: no chatter configured")
	}
	timeout := e.cfg.Timeout
	if timeout <= 0 {
		timeout = 90 * time.Second
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	maxTokens := e.cfg.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 1024
	}
	resp, err := e.cfg.Chatter.Chat(callCtx, llm.ChatRequest{
		Messages: []llm.Message{
			{Role: "system", Content: systemPrompt},
			{Role: "user", Content: prompt},
		},
		MaxTokens: maxTokens,
		JSON:      true,
	})
	if err != nil {
		return nil, resp, []string{classify(err)}, err
	}
	cands, err := parseCandidates(resp.Text, numbered, allowed, order)
	if err != nil {
		return nil, resp, []string{DegradedOutputInvalid}, err
	}
	return cands, resp, nil, nil
}

// classify maps a provider error onto the shared degrade vocabulary.
func classify(err error) string {
	switch {
	case llm.IsCode(err, llm.CodeBudgetExhausted):
		return llm.CodeBudgetExhausted
	case llm.IsCode(err, llm.CodeTimeout):
		return llm.CodeTimeout
	case llm.IsCode(err, llm.CodeUnauthorized):
		return llm.CodeUnauthorized
	default:
		return llm.CodeUnavailable
	}
}

// parseCandidates validates the model output. Anything that does not match the
// contract is an error: a half-understood answer must not become a memory.
func parseCandidates(raw string, numbered []string, allowed map[string]struct{}, order []string) ([]Candidate, error) {
	body := stripFences(raw)
	start := strings.Index(body, "{")
	end := strings.LastIndex(body, "}")
	if start < 0 || end <= start {
		return nil, errors.New("extract: model output has no JSON object")
	}
	var parsed modelResponse
	dec := json.NewDecoder(strings.NewReader(body[start : end+1]))
	if err := dec.Decode(&parsed); err != nil {
		return nil, err
	}
	out := make([]Candidate, 0, len(parsed.Candidates))
	for _, mc := range parsed.Candidates {
		kind := strings.ToLower(strings.TrimSpace(mc.Kind))
		switch kind {
		case KindFact, KindProfile, KindDecision:
		default:
			continue
		}
		statement := collapse(mc.Statement)
		if statement == "" {
			continue
		}
		if utf8.RuneCountInString(statement) > 500 {
			statement = string([]rune(statement)[:500])
		}
		confidence := mc.Confidence
		if confidence < 0 {
			confidence = 0
		}
		if confidence > 1 {
			confidence = 1
		}
		c := Candidate{
			Kind:           kind,
			Statement:      statement,
			Subject:        collapse(mc.Subject),
			Predicate:      collapse(mc.Predicate),
			Object:         collapse(mc.Object),
			Confidence:     confidence,
			Evidence:       truncateRunes(collapse(mc.Evidence), 300),
			SourceEventIDs: trustedSources(turnEventIDs(mc.SourceTurns, numbered, mc.SourceEventIDs), allowed, order),
			DedupeKey:      DedupeKey(kind, statement),
			Tier:           TierModel,
		}
		out = append(out, c)
		if len(out) >= 20 {
			break
		}
	}
	return out, nil
}

// turnEventIDs maps cited turn numbers to the events the prompt numbered,
// followed by any directly cited ids. Numbers outside the prompt are dropped.
func turnEventIDs(turns citedTurns, numbered []string, ids citedIDs) []string {
	out := make([]string, 0, len(turns)+len(ids))
	for _, i := range turns {
		if i >= 0 && i < len(numbered) {
			out = append(out, numbered[i])
		}
	}
	return append(out, ids...)
}

// trustedSources keeps only ids that were really in the window and falls back to
// the whole window when the model invented or omitted them: provenance must
// point at stored events, not at model output.
func trustedSources(given []string, allowed map[string]struct{}, order []string) []string {
	var kept []string
	seen := map[string]bool{}
	for _, id := range given {
		if _, ok := allowed[id]; !ok || seen[id] {
			continue
		}
		seen[id] = true
		kept = append(kept, id)
	}
	if len(kept) > 0 {
		return kept
	}
	all := make([]string, 0, len(order))
	for _, id := range order {
		if _, ok := allowed[id]; ok {
			all = append(all, id)
		}
	}
	return all
}

func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

func stripFences(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "```") {
		return s
	}
	s = strings.TrimPrefix(s, "```")
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		s = s[idx+1:]
	}
	if idx := strings.LastIndex(s, "```"); idx >= 0 {
		s = s[:idx]
	}
	return strings.TrimSpace(s)
}
