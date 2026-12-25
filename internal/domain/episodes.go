package domain

import (
	"strings"
	"time"

	"github.com/huu-quyet/onemem/internal/domain/event"
)

// Episode window limits. They are deliberately generous: an episode is an index
// into the journal, not a second copy of it.
const (
	maxEpisodeGoalRunes    = 500
	maxEpisodeOutcomeRunes = 1000
	maxEpisodeActionRunes  = 240
	maxEpisodeActions      = 64
	maxEpisodeEvents       = 512
)

// BuildEpisodes projects one session's journal onto task windows.
//
// The rule is deterministic and total, because the projection must be
// rebuildable: a window opens at the first user turn of the session, closes
// right before the next user turn or at session_end (or at the end of the
// journal), and never spans two sessions. A journal with no user turn produces
// no episode at all, so a resumed session that only replays context cannot
// invent one.
func BuildEpisodes(scope Scope, evs []event.Event) []EpisodeInput {
	var out []EpisodeInput
	var cur *episodeWindow

	closeWindow := func(end time.Time) {
		if cur == nil {
			return
		}
		if ep, ok := cur.episode(scope, end); ok {
			out = append(out, ep)
		}
		cur = nil
	}

	for i := range evs {
		ev := &evs[i]
		ts, err := time.Parse(time.RFC3339Nano, ev.Ts)
		if err != nil {
			ts = time.Time{}
		}
		if ev.Privacy != nil && ev.Privacy.Redacted {
			// Nothing is left to describe. A redacted request still ends the
			// window before it, or its answers would join the wrong one.
			if ev.Kind == event.KindTurn && ev.Role == event.RoleUser {
				closeWindow(ts)
			}
			continue
		}
		if ev.Kind == event.KindTurn && ev.Role == event.RoleUser {
			// A new user turn closes the previous window first: the turn that
			// opens a window belongs to that window, never to the previous one.
			closeWindow(ts)
			cur = &episodeWindow{
				agentID:   ev.AgentID,
				sessionID: ev.SessionID,
				goal:      eventText(ev),
				startedAt: ts,
				last:      ts,
			}
			cur.add(ev)
			continue
		}
		if ev.Kind == event.KindSessionEnd {
			if cur != nil {
				cur.add(ev)
				closeWindow(ts)
			}
			continue
		}
		if cur == nil {
			continue
		}
		cur.add(ev)
		cur.observe(ev)
		cur.last = ts
	}
	if cur != nil {
		closeWindow(cur.last)
	}

	return out
}

// episodeWindow accumulates one open window while the journal is scanned.
type episodeWindow struct {
	agentID   string
	sessionID string
	goal      string
	actions   []string
	outcome   string
	eventIDs  []string
	startedAt time.Time
	last      time.Time
}

func (w *episodeWindow) add(ev *event.Event) {
	if len(w.eventIDs) >= maxEpisodeEvents || ev.EventID == "" {
		return
	}
	w.eventIDs = append(w.eventIDs, ev.EventID)
}

func (w *episodeWindow) observe(ev *event.Event) {
	switch {
	case ev.Kind == event.KindToolCall && ev.Tool != nil:
		if len(w.actions) >= maxEpisodeActions {
			return
		}
		line := strings.TrimSpace(ev.Tool.Name)
		if line == "" {
			return
		}
		if input := eventText(ev); input != "" {
			line += ": " + input
		}
		w.actions = append(w.actions, clip(line, maxEpisodeActionRunes))
	case ev.Kind == event.KindTurn && ev.Role == event.RoleAssistant:
		if txt := eventText(ev); txt != "" {
			w.outcome = clip(txt, maxEpisodeOutcomeRunes)
		}
	case ev.Kind == event.KindNote:
		if txt := eventText(ev); txt != "" && w.outcome == "" {
			w.outcome = clip(txt, maxEpisodeOutcomeRunes)
		}
	}
}

func (w *episodeWindow) episode(scope Scope, end time.Time) (EpisodeInput, bool) {
	if w.goal == "" || len(w.eventIDs) == 0 {
		return EpisodeInput{}, false
	}
	if end.IsZero() || end.Before(w.startedAt) {
		end = w.startedAt
	}
	return EpisodeInput{
		ID:        EpisodeID(scope, w.sessionID, w.startedAt),
		AgentID:   w.agentID,
		SessionID: w.sessionID,
		Goal:      clip(w.goal, maxEpisodeGoalRunes),
		Actions:   w.actions,
		Outcome:   w.outcome,
		EventIDs:  w.eventIDs,
		StartedAt: w.startedAt.UTC(),
		EndedAt:   end.UTC(),
	}, true
}

// EpisodeID derives the stable id of a window from its coordinates, so a second
// projection of the same journal upserts the same row instead of inserting a
// duplicate.
func EpisodeID(scope Scope, sessionID string, startedAt time.Time) string {
	return event.DeterministicID("episode", scope.TenantID, sessionID,
		startedAt.UTC().Format(time.RFC3339Nano))
}

// eventText returns the trimmed text of an event, preferring its content and
// falling back to a tool call's input.
func eventText(ev *event.Event) string {
	if ev.Content != nil {
		if txt := strings.TrimSpace(*ev.Content); txt != "" {
			return txt
		}
	}
	if ev.Tool != nil {
		return strings.TrimSpace(string(ev.Tool.Input))
	}
	return ""
}

// clip trims s to at most n runes, appending an ellipsis when it cuts.
func clip(s string, n int) string {
	if n <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	if n < 2 {
		return string(runes[:n])
	}
	return string(runes[:n-1]) + "…"
}
