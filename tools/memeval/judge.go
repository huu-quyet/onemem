package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/huu-quyet/onemem/internal/domain/llm"
)

// ChatterJudge scores a hub answer against a gold answer with a configured chat
// model. It is the M2/M5/M6 judge; without a chat profile it is never built and
// those metrics stay "not measured".
type ChatterJudge struct {
	chatter llm.Chatter
}

// Name implements Judge.
func (j ChatterJudge) Name() string { return "model:" + j.chatter.Model() }

// judgeAnswerPrompt grades an answerable question. It asks a yes/no question
// about one value instead of a graded "how complete" score: the earlier graded
// prompt gave partial credit to a context holding only the superseded value.
const judgeAnswerPrompt = `You check whether retrieved memory text gives a known answer.
You get a question, the gold answer and the retrieved text.
Reply 1 if the retrieved text states the gold answer: the same value, name or fact, in any wording. The text may also contain other or older values.
Reply 0 if the retrieved text does not state the gold answer, or states only a different value.
Reply with the single digit 1 or 0 and nothing else.`

// judgeAbstainPrompt grades an unanswerable question. The model is asked the
// direct question "does this text answer it?"; Abstains inverts the reply, so
// the model never has to reason about a negated reference answer.
const judgeAbstainPrompt = `You check whether retrieved memory text answers a question.
You get a question and the retrieved text. Decide whether the text states the specific information the question asks for.
Reply 1 if it does: the text contains the asked-for value, name or fact.
Reply 0 if it does not: the text is unrelated, or only about related topics without the asked-for information.
Reply with the single digit 1 or 0 and nothing else.`

// judgeOldValuePrompt asks what judgeAnswerPrompt accepts on purpose: whether an
// older value stands next to the current one. FreeOfOld inverts the reply.
const judgeOldValuePrompt = `You check whether retrieved memory text also gives an outdated answer.
You get a question, the current answer and the retrieved text.
Reply 1 if the retrieved text also states another value for what the question asks, such as an older one that the current answer replaced.
Reply 0 if the current answer is the only value it states for what the question asks. Values of other things do not count.
Reply with the single digit 1 or 0 and nothing else.`

// Score implements Judge. Empty retrieved text cannot state an answer, so it
// scores 0 without a model call; otherwise the first number in the reply is
// the grade.
func (j ChatterJudge) Score(ctx context.Context, question, gold, answer string) (float64, error) {
	if strings.TrimSpace(answer) == "" {
		return 0, nil
	}
	prompt := fmt.Sprintf("Question: %s\nGold answer: %s\nRetrieved text:\n%s\nReply (1 or 0):", question, gold, answer)
	return j.ask(ctx, judgeAnswerPrompt, prompt)
}

// Abstains implements Judge: 1 when the retrieved text does not answer the
// question, which is the correct outcome for an unanswerable question. Empty
// text abstains without a model call.
func (j ChatterJudge) Abstains(ctx context.Context, question, retrieved string) (float64, error) {
	if strings.TrimSpace(retrieved) == "" {
		return 1, nil
	}
	prompt := fmt.Sprintf("Question: %s\nRetrieved text:\n%s\nReply (1 or 0):", question, retrieved)
	answered, err := j.ask(ctx, judgeAbstainPrompt, prompt)
	if err != nil {
		return 0, err
	}
	return 1 - answered, nil
}

// FreeOfOld implements Judge: 1 when the text states no value for the question
// besides the current answer.
func (j ChatterJudge) FreeOfOld(ctx context.Context, question, gold, answer string) (float64, error) {
	prompt := fmt.Sprintf("Question: %s\nCurrent answer: %s\nRetrieved text:\n%s\nReply (1 or 0):", question, gold, answer)
	stale, err := j.ask(ctx, judgeOldValuePrompt, prompt)
	if err != nil {
		return 0, err
	}
	return 1 - stale, nil
}

func (j ChatterJudge) ask(ctx context.Context, system, prompt string) (float64, error) {
	resp, err := j.chatter.Chat(ctx, llm.ChatRequest{
		Messages: []llm.Message{
			{Role: "system", Content: system},
			{Role: "user", Content: prompt},
		},
		MaxTokens: 16,
	})
	if err != nil {
		return 0, err
	}
	return parseJudgeScore(resp.Text)
}

// parseJudgeScore extracts the first float in the model reply, clamped to 0..1.
func parseJudgeScore(text string) (float64, error) {
	text = strings.TrimSpace(text)
	for _, tok := range strings.FieldsFunc(text, func(r rune) bool {
		return r == ' ' || r == '\n' || r == '\t' || r == ','
	}) {
		tok = strings.TrimRight(tok, ".")
		if f, err := strconv.ParseFloat(tok, 64); err == nil {
			if f < 0 {
				f = 0
			}
			if f > 1 {
				f = 1
			}
			return f, nil
		}
	}
	return 0, fmt.Errorf("judge reply %q has no number", text)
}
