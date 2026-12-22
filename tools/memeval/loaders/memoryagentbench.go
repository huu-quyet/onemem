package loaders

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// MemoryAgentBench ships as Parquet; this loader reads the JSONL export
// described in docs/testing.md §15. The public splits store the haystack as a
// single long document with no session boundaries, so instances loaded from
// such rows carry no gold sessions and score only latency/token metrics.
const memoryAgentBenchMaxContext = 2 << 20

type mabTurn struct {
	Role      string `json:"role"`
	Content   string `json:"content"`
	HasAnswer bool   `json:"has_answer"`
}

type mabSession struct {
	SessionID string    `json:"session_id"`
	Turns     []mabTurn `json:"turns"`
}

type mabRow struct {
	Split     string     `json:"split"`
	Context   string     `json:"context"`
	Questions []string   `json:"questions"`
	Answers   [][]string `json:"answers"`
	Metadata  struct {
		HaystackSessions []json.RawMessage `json:"haystack_sessions"`
		QuestionTypes    []string          `json:"question_types"`
	} `json:"metadata"`
}

// LoadMemoryAgentBench streams the JSONL conversion of the MemoryAgentBench
// Parquet splits.
func LoadMemoryAgentBench(r io.Reader, limit int) ([]Instance, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 1<<20), 8<<20)
	var out []Instance
	row := 0
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var raw mabRow
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			return nil, fmt.Errorf("memoryagentbench: row %d: %w", row, err)
		}
		row++
		instances, err := raw.instances(row)
		if err != nil {
			return nil, fmt.Errorf("memoryagentbench: row %d: %w", row, err)
		}
		for _, inst := range instances {
			out = append(out, inst)
			if limit > 0 && len(out) >= limit {
				return out, nil
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("memoryagentbench: scan: %w", err)
	}
	return out, nil
}

func (row mabRow) instances(rowIndex int) ([]Instance, error) {
	if len(row.Questions) == 0 {
		return nil, nil
	}
	haystack := fmt.Sprintf("mab-%s-%d", strings.ToLower(row.Split), rowIndex)
	sessions, labels := row.sessions()
	if sessions == nil {
		return nil, fmt.Errorf("context of %d chars exceeds the %d byte safety limit; "+
			"the public split stores the haystack as one document without session boundaries",
			len(row.Context), memoryAgentBenchMaxContext)
	}
	out := make([]Instance, 0, len(row.Questions))
	for i, question := range row.Questions {
		inst := Instance{
			ID:       fmt.Sprintf("%s-q%d", haystack, i+1),
			Dataset:  "memoryagentbench",
			Question: question,
			Answer:   firstAnswer(row.Answers, i),
			Category: categoryAt(row.Metadata.QuestionTypes, i),
			Language: "en",
			Haystack: haystack,
			Sessions: sessions,
		}
		inst.GoldSessions = labels
		out = append(out, inst)
	}
	return out, nil
}

// sessions prefers the benchmark's own session structure. The public Parquet
// release leaves it null, in which case the long document is ingested as one
// session of paragraph turns and no evidence labels are invented.
func (row mabRow) sessions() ([]Session, []string) {
	if len(row.Metadata.HaystackSessions) > 0 {
		var sessions []Session
		var gold []string
		for i, raw := range row.Metadata.HaystackSessions {
			parsed, err := decodeMABSession(raw, fmt.Sprintf("%s-s%d", row.Split, i+1))
			if err != nil {
				return nil, nil
			}
			id := parsed.SessionID
			if id == "" {
				id = fmt.Sprintf("%s-s%d", row.Split, i+1)
			}
			session := Session{ID: id}
			hasAnswer := false
			for _, turn := range parsed.Turns {
				if strings.TrimSpace(turn.Content) == "" {
					continue
				}
				session.Turns = append(session.Turns, Turn{Role: normalizeRole(turn.Role), Content: turn.Content})
				hasAnswer = hasAnswer || turn.HasAnswer
			}
			if len(session.Turns) == 0 {
				continue
			}
			sessions = append(sessions, session)
			if hasAnswer {
				gold = append(gold, id)
			}
		}
		return sessions, gold
	}
	if len(row.Context) > memoryAgentBenchMaxContext {
		return nil, nil
	}
	paragraphs := strings.Split(row.Context, "\n")
	session := Session{ID: fmt.Sprintf("%s-doc", row.Split)}
	for _, paragraph := range paragraphs {
		paragraph = strings.TrimSpace(paragraph)
		if paragraph == "" {
			continue
		}
		session.Turns = append(session.Turns, Turn{Role: string("user"), Content: paragraph})
	}
	if len(session.Turns) == 0 {
		return nil, nil
	}
	return []Session{session}, nil
}

// decodeMABSession accepts both shapes seen in MemoryAgentBench exports: an
// object carrying a session id and turns, or a bare array of turns.
func decodeMABSession(raw json.RawMessage, fallbackID string) (mabSession, error) {
	var asObject mabSession
	if err := json.Unmarshal(raw, &asObject); err == nil && len(asObject.Turns) > 0 {
		if asObject.SessionID == "" {
			asObject.SessionID = fallbackID
		}
		return asObject, nil
	}
	var asTurns []mabTurn
	if err := json.Unmarshal(raw, &asTurns); err != nil {
		return mabSession{}, err
	}
	return mabSession{SessionID: fallbackID, Turns: asTurns}, nil
}
func firstAnswer(answers [][]string, index int) string {
	if index >= len(answers) || len(answers[index]) == 0 {
		return ""
	}
	return answers[index][0]
}

func categoryAt(values []string, index int) string {
	if index >= len(values) {
		return ""
	}
	return values[index]
}
