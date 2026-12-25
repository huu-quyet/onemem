package e2e

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/platform/config"
)

// lessonCase asks one question about lessons attached to notes and decisions.
// never lists words of a decision that is not in force.
type lessonCase struct {
	ID       string `json:"id"`
	Match    string `json:"match"`
	Question string `json:"question"`
	Events   []struct {
		Key        string `json:"key"`
		Kind       string `json:"kind"`
		Content    string `json:"content"`
		Status     string `json:"status"`
		Mistake    string `json:"mistake"`
		Guard      string `json:"guard"`
		Supersedes string `json:"supersedes"`
	} `json:"events"`
	Want  string   `json:"want"`
	Never []string `json:"never"`
}

// TestLessonRecallEval measures lesson recall on test/eval/data/lessons.jsonl.
// Every case shares one user. Matching is lexical, so the paraphrase class is
// reported and not gated.
func TestLessonRecallEval(t *testing.T) {
	cases := loadLessonCases(t)
	h := newLimitedHarness(t, config.Config{})
	s := newSession(auth.SeedTenantID, auth.SeedUserID, "claude-code")
	_, started := h.postEvents(startEvent(s, "startup"))
	mustAccepted(t, started, 1)
	eventID, guard := map[string]string{}, map[string]string{}
	for _, c := range cases {
		for _, e := range c.Events {
			key := c.ID + "/" + e.Key
			eventID[key], guard[key] = uuid.Must(uuid.NewV7()).String(), e.Guard
			_, r := h.postEvents(s.event(event.Kind(e.Kind), func(ev *event.Event) {
				ev.EventID, ev.Content = eventID[key], &e.Content
				if e.Kind == string(event.KindDecision) {
					ev.Decision = &event.Decision{Status: e.Status, SupersedesEventID: eventID[c.ID+"/"+e.Supersedes]}
				} else {
					ev.Note = &event.Note{Visibility: "private"}
				}
				if e.Guard != "" {
					raw, _ := json.Marshal(map[string]string{"mistake": e.Mistake, "guard": e.Guard})
					ev.Extra = map[string]json.RawMessage{"x-exp.lesson": raw}
				}
			}))
			mustAccepted(t, r, 1)
		}
	}

	hit, total := map[string]int{}, map[string]int{}
	for _, c := range cases {
		key := c.ID + "/" + c.Want
		for _, kinds := range [][]string{nil, {"lesson"}} {
			_, res := h.recall(c.Question, kinds...)
			found := false
			for _, item := range res.Items {
				for _, word := range c.Never {
					if strings.Contains(item.Content, word) {
						t.Errorf("%s: a decision that is not in force surfaced: %q", c.ID, item.Content)
					}
				}
				if kinds != nil && item.Kind != "lesson" {
					t.Errorf("%s: asked for lessons, got %s %q", c.ID, item.Kind, item.Content)
				}
				if !slices.Contains(item.Provenance.EventIDs, eventID[key]) {
					continue
				}
				switch item.Kind {
				case "lesson":
					found = strings.Contains(item.Content, guard[key])
				case "decision":
				default:
					if c.Match == "lexical" {
						t.Errorf("%s: the note behind the lesson came back as %s %q", c.ID, item.Kind, item.Content)
					}
				}
			}
			total[c.Match]++
			if found {
				hit[c.Match]++
			} else if c.Match == "lexical" {
				t.Errorf("%s: %q (kinds %v) did not recall the guard", c.ID, c.Question, kinds)
			}
		}
	}
	for class, n := range total {
		t.Logf("lesson hit@%d %-11s %d/%d", h.pol.Retrieval.TopK, class, hit[class], n)
	}
}

func loadLessonCases(t *testing.T) []lessonCase {
	t.Helper()
	f, err := os.Open(filepath.Join("..", "eval", "data", "lessons.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []lessonCase
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		var c lessonCase
		if err := json.Unmarshal(lines.Bytes(), &c); err != nil {
			t.Fatal(err)
		}
		out = append(out, c)
	}
	if err := lines.Err(); err != nil || len(out) == 0 {
		t.Fatalf("no lesson cases: %v", err)
	}
	return out
}
