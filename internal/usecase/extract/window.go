package extract

import (
	"strings"
	"time"

	"github.com/huu-quyet/onemem/internal/domain/event"
)

// Window geometry from docs/memory-model.md §7.3: a window is eight turns and
// the next window starts one turn before the end of this one, so a fact that
// spans a boundary is still seen whole.
const (
	// TurnsPerWindow is the batch size the extractor sends to a model.
	TurnsPerWindow = 8
	// OverlapTurns is how many trailing turns the next window repeats.
	OverlapTurns = 1
)

// Turn is one conversational turn an extraction window may contain. Only turns
// that carry meaning are kept: tool traffic and redacted content never enter a
// window.
type Turn struct {
	EventID        string
	SessionID      string
	Role           string
	Kind           string
	Content        string
	Ts             time.Time
	RetentionClass string
}

// Window is a contiguous, ordered slice of turns with its position in the
// session.
type Window struct {
	SessionID string
	Turns     []Turn
	Index     int
	Start     time.Time
	End       time.Time
}

// FromEvent converts a stored event into a turn. It reports false for events
// the extractor must not read: tool calls and results carry no semantics, a
// redacted event has nothing left, and a session marker is not a turn.
func FromEvent(ev event.Event) (Turn, bool) {
	switch ev.Kind {
	case event.KindTurn, event.KindNote, event.KindDecision, event.KindCompaction:
	default:
		return Turn{}, false
	}
	if ev.Content == nil {
		return Turn{}, false
	}
	content := strings.TrimSpace(*ev.Content)
	if content == "" || content == "[REDACTED]" {
		return Turn{}, false
	}
	if ev.Privacy != nil && ev.Privacy.Redacted {
		return Turn{}, false
	}
	if _, found := event.DetectSecret(content); found {
		return Turn{}, false
	}
	turn := Turn{
		EventID:   ev.EventID,
		SessionID: ev.SessionID,
		Role:      string(ev.Role),
		Kind:      string(ev.Kind),
		Content:   content,
	}
	if ev.Privacy != nil {
		turn.RetentionClass = ev.Privacy.RetentionClass
	}
	if ts, err := time.Parse(time.RFC3339Nano, ev.Ts); err == nil {
		turn.Ts = ts
	}
	return turn, true
}

// FromEvents converts a batch and drops everything unusable.
func FromEvents(events []event.Event) []Turn {
	out := make([]Turn, 0, len(events))
	for _, ev := range events {
		if turn, ok := FromEvent(ev); ok {
			out = append(out, turn)
		}
	}
	return out
}

// Windows slices a session into windows. Consecutive windows share
// OverlapTurns turns, and the final window is short when the session ends
// mid-batch: the tail is processed rather than dropped.
func Windows(turns []Turn) []Window {
	if len(turns) == 0 {
		return nil
	}
	step := TurnsPerWindow - OverlapTurns
	if step <= 0 {
		step = TurnsPerWindow
	}
	var out []Window
	index := 0
	for start := 0; start < len(turns); start += step {
		end := start + TurnsPerWindow
		if end > len(turns) {
			end = len(turns)
		}
		out = append(out, newWindow(turns[start:end], index))
		index++
		if end == len(turns) {
			break
		}
	}
	return out
}

// LastWindow is the window that contains the newest turn. The worker extracts
// this one after every turn instead of re-reading the session.
func LastWindow(turns []Turn) (Window, bool) {
	windows := Windows(turns)
	if len(windows) == 0 {
		return Window{}, false
	}
	return windows[len(windows)-1], true
}

// WindowContaining returns the window that covers the given event id, so a job
// queued for one turn resolves to the same batch a re-run would produce.
func WindowContaining(turns []Turn, eventID string) (Window, bool) {
	for _, w := range Windows(turns) {
		for _, t := range w.Turns {
			if t.EventID == eventID {
				return w, true
			}
		}
	}
	return Window{}, false
}

// EventIDs lists the provenance of the window, in order.
func (w Window) EventIDs() []string {
	out := make([]string, 0, len(w.Turns))
	for _, t := range w.Turns {
		out = append(out, t.EventID)
	}
	return out
}

// Text concatenates the window for a fallback tier that has no model.
func (w Window) Text() string {
	var b strings.Builder
	for _, t := range w.Turns {
		b.WriteString(t.Role)
		b.WriteString(": ")
		b.WriteString(t.Content)
		b.WriteString("\n")
	}
	return b.String()
}

func newWindow(turns []Turn, index int) Window {
	w := Window{Turns: turns, Index: index}
	if len(turns) > 0 {
		w.SessionID = turns[0].SessionID
		w.Start = turns[0].Ts
		w.End = turns[len(turns)-1].Ts
	}
	return w
}
