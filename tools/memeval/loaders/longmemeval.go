package loaders

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/huu-quyet/onemem/internal/domain/event"
)

// LongMemEvalSession is the on-disk shape of one haystack session.
type LongMemEvalSession struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type longMemEvalInstance struct {
	QuestionID         string                 `json:"question_id"`
	QuestionType       string                 `json:"question_type"`
	Question           string                 `json:"question"`
	Answer             json.RawMessage        `json:"answer"`
	QuestionDate       string                 `json:"question_date"`
	HaystackDates      []string               `json:"haystack_dates"`
	HaystackSessionIDs []string               `json:"haystack_session_ids"`
	HaystackSessions   [][]LongMemEvalSession `json:"haystack_sessions"`
	AnswerSessionIDs   []string               `json:"answer_session_ids"`
}

// LongMemEvalCaps bounds what the streaming loader reads. A file or a single
// instance over its cap is an error, never a silent truncation.
type LongMemEvalCaps struct {
	// MaxTotalBytes bounds the bytes read from the file.
	MaxTotalBytes int64
	// MaxInstanceBytes bounds the bytes read for one instance, which the JSON
	// decoder must buffer whole. The check fires with up to one read buffer
	// (about 1 MiB) of slack.
	MaxInstanceBytes int64
}

// DefaultLongMemEvalCaps fits the published files: LongMemEval_S is about
// 265 MB with instances of a few MB; LongMemEval_M (about 2.7 GB) needs an
// explicit, larger cap.
var DefaultLongMemEvalCaps = LongMemEvalCaps{MaxTotalBytes: 1 << 30, MaxInstanceBytes: 64 << 20}

// ErrLongMemEvalTooLarge reports a file or an instance over its cap.
var ErrLongMemEvalTooLarge = errors.New("longmemeval: input exceeds the size cap")

// LoadLongMemEval streams the LongMemEval JSON array and returns at most limit
// instances under DefaultLongMemEvalCaps. It never materializes the whole
// file, because LongMemEval_S is hundreds of megabytes.
func LoadLongMemEval(r io.Reader, limit int) ([]Instance, error) {
	return LoadLongMemEvalCapped(r, limit, DefaultLongMemEvalCaps)
}

// LoadLongMemEvalCapped is LoadLongMemEval with explicit caps. A non-positive
// cap is replaced by the default.
func LoadLongMemEvalCapped(r io.Reader, limit int, caps LongMemEvalCaps) ([]Instance, error) {
	if caps.MaxTotalBytes <= 0 {
		caps.MaxTotalBytes = DefaultLongMemEvalCaps.MaxTotalBytes
	}
	if caps.MaxInstanceBytes <= 0 {
		caps.MaxInstanceBytes = DefaultLongMemEvalCaps.MaxInstanceBytes
	}
	counter := &cappedReader{r: r, total: caps.MaxTotalBytes, instance: caps.MaxInstanceBytes}
	dec := json.NewDecoder(bufio.NewReaderSize(counter, 1<<20))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("longmemeval: read array: %w", err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '[' {
		return nil, fmt.Errorf("longmemeval: expected a JSON array, got %v", tok)
	}
	var out []Instance
	for {
		if limit > 0 && len(out) >= limit {
			break
		}
		counter.mark()
		if !dec.More() {
			break
		}
		var raw longMemEvalInstance
		if err := dec.Decode(&raw); err != nil {
			if errors.Is(err, ErrLongMemEvalTooLarge) {
				return nil, fmt.Errorf("instance %d: %w", len(out), err)
			}
			return nil, fmt.Errorf("longmemeval: decode instance %d: %w", len(out), err)
		}
		out = append(out, raw.toInstance())
	}
	return out, nil
}

// cappedReader fails once the whole input or the bytes since the last mark
// exceed their caps.
type cappedReader struct {
	r               io.Reader
	total, instance int64
	read, sinceMark int64
}

func (c *cappedReader) mark() { c.sinceMark = 0 }

func (c *cappedReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if c.read >= c.total || c.sinceMark >= c.instance {
		// At the cap: a file that ends exactly here is fine, one more byte
		// is not.
		var probe [1]byte
		n, err := c.r.Read(probe[:])
		if n == 0 {
			if err == nil {
				err = io.ErrNoProgress
			}
			return 0, err
		}
		if c.read >= c.total {
			return 0, fmt.Errorf("%w: more than %d bytes in the file", ErrLongMemEvalTooLarge, c.total)
		}
		return 0, fmt.Errorf("%w: more than %d bytes in one instance", ErrLongMemEvalTooLarge, c.instance)
	}
	if left := c.total - c.read; int64(len(p)) > left {
		p = p[:left]
	}
	if left := c.instance - c.sinceMark; int64(len(p)) > left {
		p = p[:left]
	}
	n, err := c.r.Read(p)
	c.read += int64(n)
	c.sinceMark += int64(n)
	return n, err
}

func (raw longMemEvalInstance) toInstance() Instance {
	inst := Instance{
		ID:           raw.QuestionID,
		Dataset:      "longmemeval",
		Question:     raw.Question,
		QuestionDate: longMemEvalDate(raw.QuestionDate),
		Answer:       rawAnswer(raw.Answer),
		Category:     raw.QuestionType,
		Language:     "en",
		Haystack:     raw.QuestionID,
		// The benchmark marks an unanswerable question only in its id.
		Abstain: strings.HasSuffix(raw.QuestionID, "_abs"),
	}
	if !inst.Abstain {
		inst.GoldSessions = append([]string(nil), raw.AnswerSessionIDs...)
	}
	// The cleaned release lists some sessions twice in one haystack under the
	// same id (13 of 500 instances in longmemeval_s_cleaned.json, all
	// byte-identical, none a gold session). A verbatim repeat adds nothing to
	// recall, so it is dropped; a repeat with different turns keeps its content
	// under a distinct id so no conversation text is lost.
	seen := map[string]int{}
	for i, sessions := range raw.HaystackSessions {
		session := Session{ID: raw.haystackSessionID(i)}
		if i < len(raw.HaystackDates) {
			session.Date = longMemEvalDate(raw.HaystackDates[i])
		}
		for _, turn := range sessions {
			if strings.TrimSpace(turn.Content) == "" {
				continue
			}
			session.Turns = append(session.Turns, Turn{Role: normalizeRole(turn.Role), Content: turn.Content})
		}
		if len(session.Turns) == 0 {
			continue
		}
		if first, dup := seen[session.ID]; dup {
			if sameTurns(inst.Sessions[first].Turns, session.Turns) {
				continue
			}
			session.ID = fmt.Sprintf("%s#%d", session.ID, i)
		}
		seen[session.ID] = len(inst.Sessions)
		inst.Sessions = append(inst.Sessions, session)
	}
	return inst
}

func sameTurns(a, b []Turn) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (raw longMemEvalInstance) haystackSessionID(index int) string {
	if index < len(raw.HaystackSessionIDs) && raw.HaystackSessionIDs[index] != "" {
		return raw.HaystackSessionIDs[index]
	}
	return fmt.Sprintf("%s-s%d", raw.QuestionID, index)
}

func rawAnswer(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err == nil {
		return n.String()
	}
	return string(raw)
}

func longMemEvalDate(value string) string {
	// LongMemEval stores local wall-clock dates such as
	// "2023/05/20 (Sat) 02:21"; the benchmark is date-relative, not zone-aware.
	parsed, err := time.Parse("2006/01/02 (Mon) 15:04", strings.TrimSpace(value))
	if err != nil {
		return ""
	}
	return parsed.UTC().Format(time.RFC3339)
}

func normalizeRole(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case string(event.RoleAssistant):
		return string(event.RoleAssistant)
	case string(event.RoleSystem):
		return string(event.RoleSystem)
	case string(event.RoleTool):
		return string(event.RoleTool)
	default:
		return string(event.RoleUser)
	}
}

// parseAnswerString normalizes benchmark answers that are strings or numbers.
func parseAnswerString(raw json.RawMessage) string {
	return rawAnswer(raw)
}

func atoiOr(value string, fallback int) int {
	n, err := strconv.Atoi(value)
	if err != nil {
		return fallback
	}
	return n
}
