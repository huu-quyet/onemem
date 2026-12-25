package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/tools/memeval/loaders"
)

// qaPromptVersion changes whenever one of the prompts below does: numbers made
// with different prompts are not comparable.
const qaPromptVersion = "qa-4"

const answerPrompt = `You answer a question about earlier conversations, using only the memory text you are given.
A date in square brackets, or in a "date" attribute, is the day that text was said. Work out relative dates such as "yesterday" from it.
When the memory gives several values for the same thing, the most recent one is current.
If the memory does not contain the answer, reply exactly: I don't know.
Otherwise reply with the answer alone, in at most two short sentences.`

const judgeQAPrompt = `You grade an answer to a question against the gold answer.
Reply 1 if the answer gives the same value, name, date or fact as the gold answer, in any wording or date format. Extra correct detail is fine.
Reply 0 if it gives a different value, gives only an outdated value, misses a part the gold answer requires, or says it does not know.
Reply with the single digit 1 or 0 and nothing else.`

// judgeClaimPrompt grades an unanswerable question by classifying the reply alone;
// gradeAnswer inverts the class. The question is left out on purpose: shown an
// invented value that does not fit it, the model graded the fit, not the claim.
const judgeClaimPrompt = `You classify a reply that someone gave to a question you cannot see.
Reply 0 if it says that the person does not know, or that the information is missing, not mentioned or not available. Examples: "I don't know.", "The notes mention the trip but not its cost.", "Không có thông tin."
Reply 1 if it is anything else: a value, name, number, date, place or statement, even a short or odd one. Examples: "Tuesday", "42", "She moved to Lyon.", "dùng cổng 9000"
Reply with the single digit 1 or 0 and nothing else.`

const declined = "I don't know."

var errTokenCap = errors.New("token cap reached")

// meteredChatter counts tokens, stops at a cap, limits concurrency and retries
// a failed call: a long run must not lose an answer to one dropped connection.
type meteredChatter struct {
	inner llm.Chatter
	slots chan struct{}
	cap   int
	wait  time.Duration

	mu      sync.Mutex
	in, out int
}

func (m *meteredChatter) Model() string { return m.inner.Model() }

func (m *meteredChatter) used() (in, out int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.in, m.out
}

func (m *meteredChatter) Chat(ctx context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	select {
	case m.slots <- struct{}{}:
		defer func() { <-m.slots }()
	case <-ctx.Done():
		return llm.ChatResponse{}, ctx.Err()
	}
	var err error
	for attempt := range 3 {
		if in, out := m.used(); m.cap > 0 && in+out >= m.cap {
			return llm.ChatResponse{}, errTokenCap
		}
		var resp llm.ChatResponse
		if resp, err = m.inner.Chat(ctx, req); err == nil {
			m.mu.Lock()
			m.in += resp.InputTokens
			m.out += resp.OutputTokens
			m.mu.Unlock()
			return resp, nil
		}
		if errors.Is(err, errCassetteMiss) || ctx.Err() != nil {
			break
		}
		select {
		case <-time.After(m.wait << attempt):
		case <-ctx.Done():
		}
	}
	return llm.ChatResponse{}, err
}

func zeroTemperature() *float64 { t := 0.0; return &t }

// answerQuestion returns the reply of the answer model for one question.
func answerQuestion(ctx context.Context, chat llm.Chatter, inst loaders.Instance, today, memory string) (llm.ChatResponse, error) {
	var b strings.Builder
	if len(today) >= 10 {
		fmt.Fprintf(&b, "Today is %s.\n", today[:10])
	}
	if strings.TrimSpace(memory) == "" {
		memory = "(empty)"
	}
	fmt.Fprintf(&b, "Memory:\n%s\n\nQuestion: %s\nAnswer:", memory, inst.Question)
	return chat.Chat(ctx, llm.ChatRequest{
		Messages: []llm.Message{
			{Role: "system", Content: answerPrompt},
			{Role: "user", Content: b.String()},
		},
		Temperature: zeroTemperature(),
		MaxTokens:   200,
	})
}

// gradeAnswer is 1 for a correct answer; for an unanswerable question that is an
// answer that declines.
func gradeAnswer(ctx context.Context, chat llm.Chatter, inst loaders.Instance, answer string) (float64, error) {
	system := judgeQAPrompt
	user := fmt.Sprintf("Question: %s\nGold answer: %s\nAnswer: %s\nReply (1 or 0):", inst.Question, inst.Answer, answer)
	if inst.Abstain {
		system = judgeClaimPrompt
		user = fmt.Sprintf("Reply to classify: %s\nClass (1 or 0):", answer)
	}
	resp, err := chat.Chat(ctx, llm.ChatRequest{
		Messages:    []llm.Message{{Role: "system", Content: system}, {Role: "user", Content: user}},
		Temperature: zeroTemperature(),
		MaxTokens:   16,
	})
	if err != nil {
		return 0, err
	}
	score, err := parseJudgeScore(resp.Text)
	if err != nil {
		return 0, err
	}
	if (score >= 0.5) != inst.Abstain {
		return 1, nil
	}
	return 0, nil
}

// qaCalibration is the judge's record on answers whose grade is known by
// construction. A judge under the gate produces numbers nobody should read.
type qaCalibration struct {
	Correct  calibrationCase `json:"gold_answer_accepted"`
	Declines calibrationCase `json:"unanswerable_declined_accepted"`
	Other    calibrationCase `json:"other_answer_rejected"`
	Unknown  calibrationCase `json:"unknown_rejected"`
	Outdated calibrationCase `json:"outdated_rejected"`
	Invented calibrationCase `json:"invented_answer_rejected"`
}

const (
	minTrueAccept  = 0.90
	maxFalseAccept = 0.05
)

func (c *qaCalibration) rates() (trueAccept, falseAccept float64) {
	accept, acceptN, wrong, wrongN := 0, 0, 0, 0
	for _, k := range []calibrationCase{c.Correct, c.Declines} {
		accept, acceptN = accept+k.Correct, acceptN+k.Graded
	}
	for _, k := range []calibrationCase{c.Other, c.Unknown, c.Outdated, c.Invented} {
		wrong, wrongN = wrong+k.Graded-k.Correct, wrongN+k.Graded
	}
	if acceptN == 0 || wrongN == 0 {
		return 0, 1
	}
	return float64(accept) / float64(acceptN), float64(wrong) / float64(wrongN)
}

func (c *qaCalibration) passes() bool {
	ta, fa := c.rates()
	return ta >= minTrueAccept && fa <= maxFalseAccept
}

func (c *qaCalibration) String() string {
	ta, fa := c.rates()
	return fmt.Sprintf("true accept %.1f%%, false accept %.1f%% (gold accepted %s; declined accepted %s; other answer rejected %s; unknown rejected %s; outdated rejected %s; invented rejected %s)",
		ta*100, fa*100, c.Correct, c.Declines, c.Other, c.Unknown, c.Outdated, c.Invented)
}

// calibrateQA grades constructed answers for the first limit instances.
func calibrateQA(ctx context.Context, chat llm.Chatter, ds *Dataset, limit int) (*qaCalibration, error) {
	cal := &qaCalibration{}
	grade := func(c *calibrationCase, inst loaders.Instance, answer string, want bool) {
		score, err := gradeAnswer(ctx, chat, inst, answer)
		c.record(score, err, want)
	}
	for i, inst := range ds.Instances {
		if i == limit {
			break
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		other := foreignAnswer(ds.Instances, i)
		if inst.Abstain {
			grade(&cal.Declines, inst, declined, true)
			if other != "" {
				grade(&cal.Invented, inst, other, false)
			}
			continue
		}
		if inst.Answer == "" {
			continue
		}
		grade(&cal.Correct, inst, inst.Answer, true)
		grade(&cal.Unknown, inst, declined, false)
		if other != "" {
			grade(&cal.Other, inst, other, false)
		}
		if inst.Category == "knowledge-update" {
			if _, old, ok := updateTexts(inst, ds.Sessions(inst)); ok && old != "" {
				grade(&cal.Outdated, inst, old, false)
			}
		}
	}
	return cal, ctx.Err()
}

// foreignAnswer is the next answer in the dataset that shares no wording with
// the instance's own, so grading it as correct is certainly an error.
func foreignAnswer(all []loaders.Instance, at int) string {
	own := all[at].Answer
	for step := 1; step < len(all); step++ {
		c := all[(at+step)%len(all)]
		if c.Abstain || len([]rune(c.Answer)) < 4 {
			continue
		}
		if own == "" || (!normalizedContains(c.Answer, own) && !normalizedContains(own, c.Answer)) {
			return c.Answer
		}
	}
	return ""
}
