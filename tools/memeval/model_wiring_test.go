package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
	"github.com/huu-quyet/onemem/tools/memeval/loaders"
)

// echoExtractor is a stub chat model for the extraction prompt: it proposes
// every user turn of the window as a fact with high confidence, so the test
// can tell an extracted fact from a note projection.
type echoExtractor struct{ calls int }

func (e *echoExtractor) Model() string { return "stub-extractor" }

func (e *echoExtractor) Chat(_ context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	e.calls++
	var payload struct {
		Turns []struct {
			Role string `json:"role"`
			Text string `json:"text"`
		} `json:"turns"`
	}
	user := req.Messages[len(req.Messages)-1].Content
	if err := json.Unmarshal([]byte(user), &payload); err != nil {
		return llm.ChatResponse{}, fmt.Errorf("stub: prompt is not the window JSON: %w", err)
	}
	type cand struct {
		Kind       string  `json:"kind"`
		Statement  string  `json:"statement"`
		Confidence float64 `json:"confidence"`
		Evidence   string  `json:"evidence"`
	}
	var out struct {
		Candidates []cand `json:"candidates"`
	}
	out.Candidates = []cand{}
	for _, turn := range payload.Turns {
		if turn.Role == "user" {
			out.Candidates = append(out.Candidates, cand{Kind: "fact", Statement: "extracted: " + turn.Text, Confidence: 0.95, Evidence: turn.Text})
		}
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return llm.ChatResponse{}, err
	}
	return llm.ChatResponse{Text: string(raw)}, nil
}

// failingJudge always fails, standing in for an unreachable or unparsable
// judge model.
type failingJudge struct{}

func (failingJudge) Name() string { return "model:failing" }
func (failingJudge) Score(context.Context, string, string, string) (float64, error) {
	return 0, errors.New("judge unavailable")
}
func (failingJudge) FreeOfOld(context.Context, string, string, string) (float64, error) {
	return 0, errors.New("judge down")
}
func (failingJudge) Abstains(context.Context, string, string) (float64, error) {
	return 0, errors.New("judge down")
}

func extractionDataset() *Dataset {
	inst := loaders.Instance{
		ID:       "ku-x",
		Dataset:  "knowledge-update",
		Category: "knowledge-update",
		Question: "Which port does the Orchard gateway use?",
		Answer:   "9443",
		Sessions: []loaders.Session{
			{ID: "s1", Turns: []loaders.Turn{{Role: "user", Content: "The Orchard gateway uses port 8080."}},
				Notes: []string{"note-only statement about Orchard"}},
			{ID: "s2", Turns: []loaders.Turn{{Role: "user", Content: "We moved the Orchard gateway to port 9443."}}},
		},
		GoldSessions: []string{"s2"},
	}
	return &Dataset{Instances: []loaders.Instance{inst}, Haystacks: map[string][]loaders.Session{}}
}

func TestExtractRunWritesFactsOnlyThroughTheExtractor(t *testing.T) {
	pol := policy.Default()
	pol.Retrieval.TopK = evalTopK
	chat := &echoExtractor{}
	r := &runner{
		ds: extractionDataset(),
		opt: options{
			DSN: testpg.AdminDSN(t), WorkDir: t.TempDir(), Policy: pol, LexicalBase: true,
			Extract: true, ExtractAccept: 0.9, Models: evalModels{Chatter: chat},
		},
		judge: failingJudge{},
	}
	rr, err := r.runOnce(context.Background(), 1)
	if err != nil {
		t.Fatalf("runOnce: %v", err)
	}
	if chat.calls == 0 {
		t.Fatal("the extraction model was never called")
	}
	x := rr.Extraction
	if x == nil || x.Jobs != 2 || x.JobsFailed != 0 {
		t.Fatalf("extraction stats = %+v, want 2 finished jobs", x)
	}
	if x.Accepted == 0 {
		t.Fatalf("extraction accepted nothing: %+v", x)
	}
	// The lexical path reads facts only, so a hit proves an extracted fact.
	if rr.M1Instances != 1 || rr.M1 != 1 {
		t.Fatalf("M1 = %v over %d, want 1 over 1 from the extracted fact", rr.M1, rr.M1Instances)
	}
	// The failing judge must be counted, not averaged in as a zero.
	if len(rr.judgeScores) != 0 || rr.judgeFailures["M5"] != 1 {
		t.Fatalf("judge scores %v failures %v, want one M5 failure", rr.judgeScores, rr.judgeFailures)
	}
}

func TestExtractRunSkipsNotes(t *testing.T) {
	pol := policy.Default()
	pol.Retrieval.TopK = evalTopK
	r := &runner{opt: options{DSN: testpg.AdminDSN(t), WorkDir: t.TempDir(), Policy: pol}}
	ctx := context.Background()
	h, err := r.startHub(ctx, "notes-test", 1)
	if err != nil {
		t.Fatalf("start hub: %v", err)
	}
	t.Cleanup(func() { _ = h.close(context.Background()) })
	group := runGroup{key: "notes-test", sessions: extractionDataset().Instances[0].Sessions}
	if err := ingestGroup(ctx, h, group, map[string]string{}, false); err != nil {
		t.Fatalf("ingest: %v", err)
	}
	facts, err := h.st.ListFacts(ctx, domain.Scope{TenantID: auth.SeedTenantID, UserID: auth.SeedUserID, AgentID: evalAgentID})
	if err != nil {
		t.Fatalf("list facts: %v", err)
	}
	if len(facts) != 0 {
		t.Fatalf("withNotes=false still projected %d facts from notes", len(facts))
	}
}

func TestIngestMasksCredentialShapedDatasetText(t *testing.T) {
	pol := policy.Default()
	pol.Retrieval.TopK = evalTopK
	r := &runner{opt: options{DSN: testpg.AdminDSN(t), WorkDir: t.TempDir(), Policy: pol}}
	ctx := context.Background()
	h, err := r.startHub(ctx, "mask-test", 1)
	if err != nil {
		t.Fatalf("start hub: %v", err)
	}
	t.Cleanup(func() { _ = h.close(context.Background()) })
	// Real LongMemEval text contains a pasted example key; without masking the
	// hub answers 422 secret_detected and the whole run aborts.
	group := runGroup{key: "mask-test", sessions: []loaders.Session{{
		ID: "s-1",
		Turns: []loaders.Turn{
			{Role: "user", Content: "Use openai.api_key = 'sk-abcdefghijklmnopqrstuvwxyz123456' in the script."},
			{Role: "assistant", Content: "Nothing secret here."},
		},
	}}}
	if err := ingestGroup(ctx, h, group, map[string]string{}, true); err != nil {
		t.Fatalf("ingest must succeed after masking: %v", err)
	}
	if h.maskedTurns != 1 {
		t.Fatalf("maskedTurns = %d, want 1", h.maskedTurns)
	}
	if got, masked := maskCredentials("plain text"); masked || got != "plain text" {
		t.Fatalf("clean text changed: %q %v", got, masked)
	}
}

func TestFamilyMetricReportsFailedGrades(t *testing.T) {
	if got := *familyMetric([]float64{1, 0}, 3, "M5", "model:x"); !strings.Contains(got, "50.0% over 2 graded") || !strings.Contains(got, "3 grades failed") {
		t.Fatalf("familyMetric = %q", got)
	}
	if got := *familyMetric(nil, 4, "M5", "model:x"); !strings.Contains(got, "all 4 M5 grades failed") {
		t.Fatalf("familyMetric with only failures = %q", got)
	}
	if got := *familyMetric(nil, 0, "M2", "model:x"); !strings.Contains(got, "no M2 instance was judged") {
		t.Fatalf("familyMetric with nothing = %q", got)
	}
}

func TestJudgeNoteListsEveryFamily(t *testing.T) {
	m5 := "80.0% over 10 graded instances (judge=model:x)"
	note := judgeNote(judgeSummary{M5: &m5})
	for _, want := range []string{"M2 QA accuracy: not measured", "M5 update/abstention: " + m5, "M6 MemoryAgentBench: not measured"} {
		if !strings.Contains(note, want) {
			t.Fatalf("judgeNote = %q, missing %q", note, want)
		}
	}
}

func TestBuildRunCountsDegradeCodes(t *testing.T) {
	rr := buildRun(1, []instanceResult{
		{Dataset: "d", Degraded: []string{"rerank_disabled"}},
		{Dataset: "d", Degraded: []string{"rerank_disabled", "embed_timeout"}},
		{Dataset: "d"},
	})
	if rr.Degraded["rerank_disabled"] != 2 || rr.Degraded["embed_timeout"] != 1 {
		t.Fatalf("degraded = %v", rr.Degraded)
	}
}

func TestLoadEvalModelsRefusesUnconfiguredCapabilities(t *testing.T) {
	empty := func() (config.Models, error) { return config.Models{}, nil }
	for name, need := range map[string]modelNeeds{
		"embed":  {Embed: true},
		"rerank": {Rerank: true},
		"chat":   {Chat: true},
	} {
		if _, err := loadEvalModels(need, empty); err == nil {
			t.Fatalf("%s: an unconfigured capability was accepted", name)
		}
	}
	got, err := loadEvalModels(modelNeeds{}, func() (config.Models, error) {
		return config.Models{}, errors.New("must not be called")
	})
	if err != nil || got.Embedder != nil || got.Reranker != nil || got.Chatter != nil {
		t.Fatalf("no needs = %+v, %v", got, err)
	}
}

func TestJobStatsReadsTheJobRow(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{
		"turns": 3, "candidates": 2, "created": 2, "accepted": 1, "held": 1,
		"tiers": map[string]int{"model": 2}, "degraded": []string{"extract_output_invalid"},
	})
	got, err := jobStats(domain.Job{Status: "done", Stats: raw})
	if err != nil {
		t.Fatalf("jobStats: %v", err)
	}
	if got.Jobs != 1 || got.JobsFailed != 0 || got.Accepted != 1 || got.Held != 1 || got.Tiers["model"] != 2 || got.Degraded["extract_output_invalid"] != 1 {
		t.Fatalf("jobStats = %+v", got)
	}
	failed, err := jobStats(domain.Job{Status: "failed"})
	if err != nil || failed.JobsFailed != 1 {
		t.Fatalf("failed job = %+v, %v", failed, err)
	}
}

func TestJudgeFamilyRoutesEachSet(t *testing.T) {
	cases := []struct {
		result instanceResult
		want   string
	}{
		{instanceResult{Dataset: "memoryagentbench"}, "M6"},
		{instanceResult{Dataset: "knowledge-update", Category: "knowledge-update"}, "M5"},
		{instanceResult{Dataset: "abstention", Abstain: true}, "M5"},
		{instanceResult{Dataset: "skill-procedure", Category: "skill-procedure"}, "M5"},
		{instanceResult{Dataset: "longmemeval", Category: "multi-session"}, "M2"},
		{instanceResult{Dataset: "locomo", Category: "1"}, "M2"},
	}
	for _, c := range cases {
		if got := judgeFamily(c.result); got != c.want {
			t.Fatalf("judgeFamily(%s/%s) = %s, want %s", c.result.Dataset, c.result.Category, got, c.want)
		}
	}
}
