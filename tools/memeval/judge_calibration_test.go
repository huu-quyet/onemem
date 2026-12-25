package main

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
	"github.com/huu-quyet/onemem/tools/memeval/loaders"
)

// countingChat replies with a fixed text and counts calls.
type countingChat struct {
	reply string
	calls int
	last  llm.ChatRequest
}

func (c *countingChat) Model() string { return "count-judge" }
func (c *countingChat) Chat(_ context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	c.calls++
	c.last = req
	return llm.ChatResponse{Text: c.reply}, nil
}

func TestEmptyRetrievalIsGradedWithoutTheModel(t *testing.T) {
	chat := &countingChat{reply: "1"}
	j := ChatterJudge{chatter: chat}
	if s, err := j.Score(context.Background(), "q", "gold", "  \n"); err != nil || s != 0 {
		t.Fatalf("Score(empty) = %v, %v; want 0", s, err)
	}
	if s, err := j.Abstains(context.Background(), "q", ""); err != nil || s != 1 {
		t.Fatalf("Abstains(empty) = %v, %v; want 1", s, err)
	}
	if chat.calls != 0 {
		t.Fatalf("empty text reached the model %d times", chat.calls)
	}
}

func TestAbstainsInvertsTheAnsweredGrade(t *testing.T) {
	for reply, want := range map[string]float64{"1": 0, "0": 1, "0.25": 0.75} {
		chat := &countingChat{reply: reply}
		got, err := ChatterJudge{chatter: chat}.Abstains(context.Background(), "How many engineers?", "The team has six engineers.")
		if err != nil || got != want {
			t.Fatalf("reply %q: Abstains = %v, %v; want %v", reply, got, err, want)
		}
		if chat.last.Messages[0].Content != judgeAbstainPrompt {
			t.Fatal("Abstains must use the abstention prompt")
		}
		if strings.Contains(chat.last.Messages[1].Content, "Gold answer") {
			t.Fatal("an unanswerable question has no gold answer to show the judge")
		}
	}
}

func TestScoreUsesTheAnswerPrompt(t *testing.T) {
	chat := &countingChat{reply: "1"}
	if _, err := (ChatterJudge{chatter: chat}).Score(context.Background(), "q", "9443", "port 9443"); err != nil {
		t.Fatal(err)
	}
	if chat.last.Messages[0].Content != judgeAnswerPrompt || !strings.Contains(chat.last.Messages[1].Content, "Gold answer: 9443") {
		t.Fatalf("Score request = %+v", chat.last.Messages)
	}
}

// scriptedJudge grades by substring so calibration bookkeeping can be checked
// without a model; it records every text it was shown.
type scriptedJudge struct {
	mu        sync.Mutex
	scored    []string
	abstained []string
}

func (j *scriptedJudge) Name() string { return "model:scripted" }
func (j *scriptedJudge) Score(_ context.Context, _, gold, answer string) (float64, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.scored = append(j.scored, answer)
	if strings.Contains(answer, gold) {
		return 1, nil
	}
	return 0, nil
}
func (j *scriptedJudge) Abstains(_ context.Context, _, retrieved string) (float64, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.abstained = append(j.abstained, retrieved)
	if strings.Contains(retrieved, "9443") {
		return 0, nil
	}
	return 1, nil
}

func (j *scriptedJudge) FreeOfOld(_ context.Context, _, _, answer string) (float64, error) {
	if strings.Contains(answer, "8080") {
		return 0, nil
	}
	return 1, nil
}

func calibrationDataset() *Dataset {
	ku := loaders.Instance{
		ID: "ku", Dataset: "knowledge-update", Category: "knowledge-update",
		Question: "Which port does the Orchard staging gateway listen on?", Answer: "9443",
		Sessions: []loaders.Session{
			{ID: "s1", Turns: []loaders.Turn{{Role: "user", Content: "The Orchard staging gateway listens on port 8080."}}},
			{ID: "s2", Turns: []loaders.Turn{{Role: "assistant", Content: "The Willow review is on Thursday."}}},
			{ID: "s3", Turns: []loaders.Turn{{Role: "user", Content: "We moved the Orchard staging gateway to port 9443."}}},
		},
		GoldSessions: []string{"s3"},
	}
	ab := loaders.Instance{
		ID: "ab", Dataset: "abstention", Category: "abstention", Abstain: true,
		Question: "What is the SLA for the Frankfurt region?",
		Sessions: []loaders.Session{
			{ID: "a1", Turns: []loaders.Turn{{Role: "user", Content: "The Frankfurt region is not used by this deployment."}}},
		},
	}
	return &Dataset{Instances: []loaders.Instance{ku, ab}, Haystacks: map[string][]loaders.Session{}}
}

func TestCalibrationBuildsTextsOfKnownGrade(t *testing.T) {
	j := &scriptedJudge{}
	cal, err := calibrateJudge(context.Background(), j, calibrationDataset())
	if err != nil || cal == nil {
		t.Fatalf("calibrate: %v, %v", cal, err)
	}
	for name, c := range map[string]calibrationCase{
		"answer present": cal.AnswerPresent, "old and new": cal.OldAndNew, "superseded only": cal.SupersededOnly,
		"near miss": cal.NearMiss, "answer not absent": cal.AnswerNotAbsent,
		"old value flagged": cal.OldFlagged, "answer alone": cal.CurrentOnly,
	} {
		if c.Graded != 1 || c.Correct != 1 {
			t.Fatalf("%s = %+v, want 1/1 from a judge that is right by construction", name, c)
		}
	}
	// The superseded text is the older Orchard statement, not the distractor.
	var superseded string
	for _, text := range j.scored {
		if !strings.Contains(text, "9443") {
			superseded = text
		}
	}
	if superseded != "The Orchard staging gateway listens on port 8080." {
		t.Fatalf("superseded text = %q", superseded)
	}
	if got := cal.Summary(); !strings.Contains(got, "superseded-only rejected 100% (1/1)") {
		t.Fatalf("summary = %q", got)
	}
}

func TestCalibrationCountsFailuresApart(t *testing.T) {
	cal, err := calibrateJudge(context.Background(), failingJudge{}, calibrationDataset())
	if err != nil {
		t.Fatal(err)
	}
	if cal.AnswerPresent.Graded != 0 || cal.AnswerPresent.Failed != 1 || cal.AnswerPresent.String() != "n/a" {
		t.Fatalf("failed grades must not count as graded: %+v", cal.AnswerPresent)
	}
}

func TestCalibrationSkipsDatasetsWithoutKnownGrades(t *testing.T) {
	ds := &Dataset{Instances: []loaders.Instance{{ID: "q", Question: "What?", Answer: "x",
		Sessions: []loaders.Session{{ID: "s", Turns: []loaders.Turn{{Role: "user", Content: "nothing here"}}}}}}}
	cal, err := calibrateJudge(context.Background(), &scriptedJudge{}, ds)
	if err != nil || cal != nil {
		t.Fatalf("calibration = %+v, %v; want nil without gold sessions", cal, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := calibrateJudge(ctx, &scriptedJudge{}, calibrationDataset()); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled calibration err = %v", err)
	}
}

// An unanswerable question is graded on the recalled items, not on the
// rendered context, which always repeats the question in its user block.
func TestAbstentionIsGradedOnRecalledItemsOnly(t *testing.T) {
	pol := policy.Default()
	pol.Retrieval.TopK = evalTopK
	ab := calibrationDataset().Instances[1]
	ab.Sessions[0].Notes = []string{"The Frankfurt region is not used by this deployment."}
	j := &scriptedJudge{}
	r := &runner{
		ds:    &Dataset{Instances: []loaders.Instance{ab}, Haystacks: map[string][]loaders.Session{}},
		opt:   options{DSN: testpg.AdminDSN(t), WorkDir: t.TempDir(), Policy: pol, LexicalBase: true},
		judge: j,
	}
	rr, err := r.runOnce(context.Background(), 1)
	if err != nil {
		t.Fatalf("runOnce: %v", err)
	}
	if len(j.abstained) != 1 || len(j.scored) != 0 {
		t.Fatalf("abstention graded via Abstains %d times, Score %d times; want 1 and 0", len(j.abstained), len(j.scored))
	}
	if strings.Contains(j.abstained[0], ab.Question) {
		t.Fatalf("the judge saw the rendered question: %q", j.abstained[0])
	}
	if !strings.Contains(j.abstained[0], "Frankfurt region is not used") {
		t.Fatalf("the judge did not see the recalled fact: %q", j.abstained[0])
	}
	if len(rr.judgeScores) != 1 || rr.judgeScores[0].Family != "M5" || rr.judgeScores[0].Score != 1 {
		t.Fatalf("judge scores = %+v, want one M5 abstention", rr.judgeScores)
	}
}

func TestFreeOfOldInvertsTheStaleGrade(t *testing.T) {
	for reply, want := range map[string]float64{"1": 0, "0": 1} {
		chat := &countingChat{reply: reply}
		got, err := ChatterJudge{chatter: chat}.FreeOfOld(context.Background(), "Which port?", "9443", "8080, now 9443")
		if err != nil || got != want {
			t.Fatalf("reply %q: FreeOfOld = %v, %v; want %v", reply, got, err, want)
		}
		if chat.last.Messages[0].Content != judgeOldValuePrompt || !strings.Contains(chat.last.Messages[1].Content, "Current answer: 9443") {
			t.Fatalf("FreeOfOld request = %+v", chat.last.Messages)
		}
	}
}

// M5 accepts an answer that also states the old value, so the rate of clean
// answers must show it.
func TestAnswersWithOldValuesAreReportedApart(t *testing.T) {
	pol := policy.Default()
	pol.Retrieval.TopK = evalTopK
	run := func(old string) summary {
		ku := calibrationDataset().Instances[0]
		ku.Sessions[0].Notes = []string{old}
		ku.Sessions[2].Notes = []string{"The Orchard staging gateway listens on port 9443."}
		r := &runner{
			ds:    &Dataset{Instances: []loaders.Instance{ku}, Haystacks: map[string][]loaders.Session{}},
			opt:   options{DSN: testpg.AdminDSN(t), WorkDir: t.TempDir(), Policy: pol, LexicalBase: true},
			judge: &scriptedJudge{},
		}
		rr, err := r.runOnce(context.Background(), 1)
		if err != nil {
			t.Fatalf("runOnce: %v", err)
		}
		return combine([]runResult{rr}, 1, r.judge.Name())
	}
	for old, want := range map[string]string{
		"The Orchard staging gateway listens on port 8080.": "0.0% over 1 graded",
		"The Orchard team meets on Monday.":                 "100.0% over 1 graded",
	} {
		s := run(old)
		if !strings.Contains(*s.Judge.M5, "100.0% over 1 graded") || !strings.Contains(s.Judge.OldFree, want) {
			t.Errorf("%q: M5 = %s, free of old values = %s, want %s", old, *s.Judge.M5, s.Judge.OldFree, want)
		}
		if note := judgeNote(s.Judge); !strings.Contains(note, "free of old values: "+want) {
			t.Errorf("judgeNote = %q", note)
		}
	}
}

func TestFailedOldValueGradesLeaveM5Alone(t *testing.T) {
	rr := buildRun(1, []instanceResult{{Category: "knowledge-update", JudgeScore: 1, JudgeScored: true, OldFreeFailed: true}})
	s := combine([]runResult{rr}, 1, "model:x")
	if !strings.HasPrefix(*s.Judge.M5, "100.0% over 1") || !strings.Contains(s.Judge.OldFree, "all 1 old-value grades failed") {
		t.Fatalf("M5 = %s, free of old values = %s", *s.Judge.M5, s.Judge.OldFree)
	}
}

func TestCalibrationSkipsAHaystackNoJudgeCanRead(t *testing.T) {
	ds := calibrationDataset()
	ds.Instances = ds.Instances[1:]
	ds.Instances[0].Sessions[0].Turns[0].Content = strings.Repeat("x ", maxNearMissBytes)
	j := &scriptedJudge{}
	cal, err := calibrateJudge(context.Background(), j, ds)
	if err != nil || cal == nil || len(j.abstained) != 0 {
		t.Fatalf("calibration = %+v, %v after %d grades; want a skip", cal, err, len(j.abstained))
	}
	if got := cal.Summary(); !strings.Contains(got, "near-miss abstained n/a, 1 too long") {
		t.Fatalf("summary = %q", got)
	}
}

func TestRecalledTextJoinsNonEmptyItems(t *testing.T) {
	got := recalledText([]recallItem{{Content: " a "}, {Content: ""}, {Content: "b"}})
	if got != "a\nb" {
		t.Fatalf("recalledText = %q", got)
	}
}
