package e2e

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/platform/config"
)

// decisionCase asks one question about a small register. never lists the
// decisions that must not surface: superseded, rejected or only proposed.
type decisionCase struct {
	ID        string `json:"id"`
	Match     string `json:"match"`
	Question  string `json:"question"`
	Decisions []struct {
		Key        string `json:"key"`
		Statement  string `json:"statement"`
		Topic      string `json:"topic"`
		Rationale  string `json:"rationale"`
		Status     string `json:"status"`
		Supersedes string `json:"supersedes"`
	} `json:"decisions"`
	Want  string   `json:"want"`
	Never []string `json:"never"`
}

// TestDecisionRecallEval measures the decision register on
// test/eval/data/decisions.jsonl. Every case shares one user, so each question
// competes with the decisions of all the others. A stale decision is a failure
// in any class. A miss is a failure only where the words overlap: matching is
// lexical, so the paraphrase and cross-language classes are reported, not gated.
func TestDecisionRecallEval(t *testing.T) {
	cases := loadDecisionCases(t)
	h := newLimitedHarness(t, config.Config{})
	s := newSession(auth.SeedTenantID, auth.SeedUserID, "claude-code")
	_, started := h.postEvents(startEvent(s, "startup"))
	mustAccepted(t, started, 1)
	eventID := map[string]string{}
	for _, c := range cases {
		ids := map[string]string{}
		for _, d := range c.Decisions {
			ids[d.Key] = uuid.Must(uuid.NewV7()).String()
			eventID[c.ID+"/"+d.Key] = ids[d.Key]
			_, r := h.postEvents(s.event(event.KindDecision, func(e *event.Event) {
				e.EventID, e.Content = ids[d.Key], &d.Statement
				e.Decision = &event.Decision{Status: d.Status, Scope: d.Topic, Rationale: d.Rationale, SupersedesEventID: ids[d.Supersedes]}
			}))
			mustAccepted(t, r, 1)
		}
	}

	type tally struct{ hit, total int }
	hits := map[string]*tally{}
	stale := 0
	for _, c := range cases {
		_, res := h.recall(c.Question)
		var found []string
		for _, item := range res.Items {
			if item.Kind == "decision" {
				found = append(found, item.Provenance.EventIDs...)
			}
			if item.Kind == "event" {
				t.Errorf("%s: the journal answered with %q", c.ID, item.Content)
			}
		}
		for _, key := range c.Never {
			if slices.Contains(found, eventID[c.ID+"/"+key]) {
				stale++
				t.Errorf("%s: recalled the decision %q, which is not in force", c.ID, key)
			}
		}
		if c.Want == "" {
			continue
		}
		if hits[c.Match] == nil {
			hits[c.Match] = &tally{}
		}
		hits[c.Match].total++
		if slices.Contains(found, eventID[c.ID+"/"+c.Want]) {
			hits[c.Match].hit++
		} else if c.Match == "lexical" || c.Match == "rationale" {
			t.Errorf("%s: %q did not recall the decision in force", c.ID, c.Question)
		}
	}
	for class, n := range hits {
		t.Logf("decision hit@%d %-14s %d/%d", h.pol.Retrieval.TopK, class, n.hit, n.total)
	}
	t.Logf("decisions not in force that surfaced: %d", stale)
}

func loadDecisionCases(t *testing.T) []decisionCase {
	t.Helper()
	f, err := os.Open(filepath.Join("..", "eval", "data", "decisions.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []decisionCase
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		var c decisionCase
		if err := json.Unmarshal(lines.Bytes(), &c); err != nil {
			t.Fatal(err)
		}
		out = append(out, c)
	}
	if err := lines.Err(); err != nil || len(out) == 0 {
		t.Fatalf("no decision cases: %v", err)
	}
	return out
}
