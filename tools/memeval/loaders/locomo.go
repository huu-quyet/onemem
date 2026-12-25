package loaders

import (
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

type locomoTurn struct {
	Speaker string `json:"speaker"`
	DiaID   string `json:"dia_id"`
	Text    string `json:"text"`
}

type locomoQA struct {
	Question string          `json:"question"`
	Answer   json.RawMessage `json:"answer"`
	Evidence []string        `json:"evidence"`
	Category int             `json:"category"`
}

type locomoSample struct {
	SampleID     string                     `json:"sample_id"`
	QA           []locomoQA                 `json:"qa"`
	Conversation map[string]json.RawMessage `json:"conversation"`
}

var locomoSessionKey = regexp.MustCompile(`^session_(\d+)$`)

// LoadLoCoMo parses the ten LoCoMo conversations. Each conversation is one
// haystack; every question in it becomes an instance that shares the haystack,
// so the harness ingests a conversation once instead of once per question.
//
// LoCoMo is licensed CC BY-NC 4.0 and is evaluation-only: the harness never
// writes its text into the repository or a report.
func LoadLoCoMo(r io.Reader, limit int) ([]Instance, error) {
	raw, err := io.ReadAll(io.LimitReader(r, 64<<20))
	if err != nil {
		return nil, fmt.Errorf("locomo: read: %w", err)
	}
	var samples []locomoSample
	if err := json.Unmarshal(raw, &samples); err != nil {
		return nil, fmt.Errorf("locomo: decode: %w", err)
	}
	var out []Instance
	haystacks := map[string][]Session{}
loop:
	for _, sample := range samples {
		key := "locomo-" + sample.SampleID
		sessions := sample.sessions()
		haystacks[key] = sessions
		for i, qa := range sample.QA {
			inst := Instance{
				ID:       fmt.Sprintf("%s-q%d", key, i+1),
				Dataset:  "locomo",
				Question: qa.Question,
				Answer:   rawAnswer(qa.Answer),
				Category: locomoCategory(qa.Category),
				Language: "en",
				Haystack: key,
			}
			// Category 5 questions are adversarial: the conversation does not
			// contain an answer, so they belong to the abstention diagnostic.
			if qa.Category == 5 {
				inst.Abstain = true
			} else {
				inst.GoldSessions = locomoGoldSessions(key, qa.Evidence)
			}
			out = append(out, inst)
			if limit > 0 && len(out) >= limit {
				break loop
			}
		}
	}
	// The caller needs the haystacks; they are attached to the first instance
	// of each conversation by the dataset loader through HaystackSessions.
	first := map[string]bool{}
	for i := range out {
		if first[out[i].Haystack] {
			continue
		}
		first[out[i].Haystack] = true
		out[i].Sessions = haystacks[out[i].Haystack]
	}
	return out, nil
}

func (sample locomoSample) sessions() []Session {
	type numbered struct {
		number int
		sess   Session
	}
	var found []numbered
	for key, value := range sample.Conversation {
		match := locomoSessionKey.FindStringSubmatch(key)
		if match == nil {
			continue
		}
		number, err := strconv.Atoi(match[1])
		if err != nil {
			continue
		}
		var turns []locomoTurn
		if err := json.Unmarshal(value, &turns); err != nil {
			continue
		}
		sess := Session{ID: fmt.Sprintf("locomo-%s-s%d", sample.SampleID, number)}
		if rawDate, ok := sample.Conversation[fmt.Sprintf("%s_date_time", key)]; ok {
			var text string
			if json.Unmarshal(rawDate, &text) == nil {
				sess.Date = locomoDate(text)
			}
		}
		for _, turn := range turns {
			if strings.TrimSpace(turn.Text) == "" {
				continue
			}
			sess.Turns = append(sess.Turns, Turn{Role: normalizeRole(turn.Speaker), Content: turn.Text, Speaker: turn.Speaker})
		}
		if len(sess.Turns) > 0 {
			found = append(found, numbered{number: number, sess: sess})
		}
	}
	sort.Slice(found, func(i, j int) bool { return found[i].number < found[j].number })
	sessions := make([]Session, 0, len(found))
	for _, item := range found {
		sessions = append(sessions, item.sess)
	}
	return sessions
}

func locomoGoldSessions(key string, evidence []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, ref := range evidence {
		number, ok := locomoDiaSession(ref)
		if !ok {
			continue
		}
		id := fmt.Sprintf("%s-s%d", key, number)
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

func locomoDiaSession(ref string) (int, bool) {
	ref = strings.TrimSpace(ref)
	if !strings.HasPrefix(ref, "D") {
		return 0, false
	}
	number, _, ok := strings.Cut(strings.TrimPrefix(ref, "D"), ":")
	if !ok {
		return 0, false
	}
	parsed, err := strconv.Atoi(number)
	if err != nil {
		return 0, false
	}
	return parsed, true
}

func locomoDate(value string) string {
	parsed, err := time.Parse("3:04 pm on 2 January, 2006", strings.TrimSpace(value))
	if err != nil {
		return ""
	}
	return parsed.UTC().Format(time.RFC3339)
}

func locomoCategory(category int) string {
	switch category {
	case 1:
		return "multi-hop"
	case 2:
		return "temporal"
	case 3:
		return "open-domain"
	case 4:
		return "single-hop"
	case 5:
		return "adversarial"
	default:
		return fmt.Sprintf("category-%d", category)
	}
}
