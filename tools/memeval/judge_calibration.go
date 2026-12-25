package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/huu-quyet/onemem/internal/domain/fts"
	"github.com/huu-quyet/onemem/tools/memeval/loaders"
)

// recalledText is what an abstention grade sees: the recalled items only,
// one per line, without the rendered context's other blocks.
func recalledText(items []recallItem) string {
	parts := make([]string, 0, len(items))
	for _, item := range items {
		if text := strings.TrimSpace(item.Content); text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n")
}

// Judge calibration grades fixed texts whose correct grade is known by
// construction, before any hub answer is graded, so every judged number in a
// report sits next to how often the same judge is right on known inputs. The
// texts are built from the dataset's own sessions with generic rules; no
// instance id or answer is special-cased:
//
//   - answer present: the gold-session turns that contain the gold answer.
//     Score must accept it.
//   - old and new: the superseded turn followed by the answer turn. Score must
//     accept it (the current value is stated), FreeOfOld must flag it, and
//     FreeOfOld must pass the answer turn alone.
//   - superseded only: the non-gold turn sharing the most query terms with the
//     answer turn that does not contain the gold answer. Score must reject it.
//   - near miss: every turn of an unanswerable instance's haystack, which by
//     construction does not answer it. Abstains must abstain. A haystack over
//     maxNearMissBytes is counted and not graded: no recall is that long, and one would not
//     fit the context of the judge.
//   - answer present, abstention mode: an answerable question with its answer
//     turn. Abstains must not abstain.
//
// Empty text is graded without a model call (Score 0, Abstains 1), so it needs
// no calibration case.
type judgeCalibration struct {
	AnswerPresent   calibrationCase `json:"answer_present_accepted"`
	OldAndNew       calibrationCase `json:"old_and_new_accepted"`
	SupersededOnly  calibrationCase `json:"superseded_only_rejected"`
	NearMiss        calibrationCase `json:"near_miss_abstained"`
	AnswerNotAbsent calibrationCase `json:"answer_present_not_abstained"`
	OldFlagged      calibrationCase `json:"old_and_new_flagged"`
	CurrentOnly     calibrationCase `json:"answer_alone_free_of_old"`
}

const maxNearMissBytes = 64 << 10

// calibrationCase counts how often the judge gave the known-correct grade.
// A grade of at least 0.5 counts as an accept (or an abstain).
type calibrationCase struct {
	Correct int `json:"correct"`
	Graded  int `json:"graded"`
	Failed  int `json:"failed,omitempty"`
	// Skipped counts the texts too long to show a judge.
	Skipped int `json:"skipped,omitempty"`
}

func (c *calibrationCase) record(score float64, err error, wantHigh bool) {
	if err != nil {
		c.Failed++
		return
	}
	c.Graded++
	if (score >= 0.5) == wantHigh {
		c.Correct++
	}
}

func (c calibrationCase) String() string {
	s := "n/a"
	if c.Graded > 0 {
		s = fmt.Sprintf("%.0f%% (%d/%d)", float64(c.Correct)*100/float64(c.Graded), c.Correct, c.Graded)
	}
	if c.Skipped > 0 {
		s += fmt.Sprintf(", %d too long", c.Skipped)
	}
	if c.Graded > 0 && c.Failed > 0 {
		s += fmt.Sprintf(", %d failed", c.Failed)
	}
	return s
}

// Summary is the one-line form printed next to the judged metrics.
func (c *judgeCalibration) Summary() string {
	if c == nil {
		return "not run"
	}
	return fmt.Sprintf("answer present accepted %s; old+new accepted %s; superseded-only rejected %s; near-miss abstained %s; answer present not abstained %s; old value flagged %s; answer alone free of old values %s",
		c.AnswerPresent, c.OldAndNew, c.SupersededOnly, c.NearMiss, c.AnswerNotAbsent, c.OldFlagged, c.CurrentOnly)
}

// calibrateJudge grades the calibration texts for every instance that yields
// them. It returns nil when no instance does (for example a dataset without
// knowledge-update or abstention questions).
func calibrateJudge(ctx context.Context, judge Judge, ds *Dataset) (*judgeCalibration, error) {
	var cal judgeCalibration
	found := false
	for _, inst := range ds.Instances {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		sessions := ds.Sessions(inst)
		if inst.Abstain {
			haystack := sessionText(sessions)
			if haystack == "" {
				continue
			}
			found = true
			if len(haystack) > maxNearMissBytes {
				cal.NearMiss.Skipped++
				continue
			}
			score, err := judge.Abstains(ctx, inst.Question, haystack)
			cal.NearMiss.record(score, err, true)
			continue
		}
		answerTurn, superseded, ok := updateTexts(inst, sessions)
		if !ok {
			continue
		}
		found = true
		score, err := judge.Score(ctx, inst.Question, inst.Answer, answerTurn)
		cal.AnswerPresent.record(score, err, true)
		score, err = judge.Abstains(ctx, inst.Question, answerTurn)
		cal.AnswerNotAbsent.record(score, err, false)
		if superseded == "" {
			continue
		}
		score, err = judge.Score(ctx, inst.Question, inst.Answer, superseded+"\n"+answerTurn)
		cal.OldAndNew.record(score, err, true)
		if inst.Category == "knowledge-update" {
			score, err = judge.FreeOfOld(ctx, inst.Question, inst.Answer, superseded+"\n"+answerTurn)
			cal.OldFlagged.record(score, err, false)
			score, err = judge.FreeOfOld(ctx, inst.Question, inst.Answer, answerTurn)
			cal.CurrentOnly.record(score, err, true)
		}
		score, err = judge.Score(ctx, inst.Question, inst.Answer, superseded)
		cal.SupersededOnly.record(score, err, false)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !found {
		return nil, nil
	}
	return &cal, nil
}

// updateTexts returns the gold-session turns that state the gold answer and,
// when one exists, the closest non-gold turn that does not (the superseded
// statement of a knowledge-update question). ok is false when no gold turn
// contains the answer, because then "answer present" is not known.
func updateTexts(inst loaders.Instance, sessions []loaders.Session) (answer, superseded string, ok bool) {
	if inst.Answer == "" || len(inst.GoldSessions) == 0 {
		return "", "", false
	}
	gold := map[string]bool{}
	for _, id := range inst.GoldSessions {
		gold[id] = true
	}
	var answerTurns, others []string
	for _, s := range sessions {
		for _, t := range s.Turns {
			text := strings.TrimSpace(t.Content)
			if text == "" {
				continue
			}
			switch {
			case gold[s.ID] && normalizedContains(text, inst.Answer):
				answerTurns = append(answerTurns, text)
			case !gold[s.ID] && !normalizedContains(text, inst.Answer):
				others = append(others, text)
			}
		}
	}
	if len(answerTurns) == 0 {
		return "", "", false
	}
	answer = strings.Join(answerTurns, "\n")
	want := map[string]bool{}
	for _, term := range fts.Terms(answer) {
		want[term] = true
	}
	best := 0
	for _, text := range others {
		shared := 0
		for _, term := range fts.Terms(text) {
			if want[term] {
				shared++
			}
		}
		if shared > best {
			best, superseded = shared, text
		}
	}
	// A turn sharing fewer than two terms is a distractor, not an older value.
	if best < 2 {
		superseded = ""
	}
	return answer, superseded, true
}

// sessionText joins every turn of a haystack.
func sessionText(sessions []loaders.Session) string {
	var parts []string
	for _, s := range sessions {
		for _, t := range s.Turns {
			if text := strings.TrimSpace(t.Content); text != "" {
				parts = append(parts, text)
			}
		}
	}
	return strings.Join(parts, "\n")
}

// attachCalibration records the calibration on the report and next to every
// judge summary, overall and per dataset, so no judged number is printed
// without it.
func attachCalibration(report *Report, cal *judgeCalibration) {
	if cal == nil {
		return
	}
	report.JudgeCalibration = cal
	report.Metrics.Judge.Calibration = cal.Summary()
	for name, s := range report.PerDataset {
		s.Judge.Calibration = cal.Summary()
		report.PerDataset[name] = s
	}
}
