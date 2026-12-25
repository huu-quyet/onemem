// Package memory holds memory operations that combine the event journal with
// projections: compaction today, and extraction/consolidation in later phases.
package memory

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/domain/tokens"
)

// CompactResult reports the summary generation written for a session.
type CompactResult struct {
	Summary       string
	Generation    int
	Tokens        int
	FromSeq       int64
	ToSeq         int64
	EpochCold     int64
	SummaryText   string
	Strategy      string
	Degraded      []string
	PromptVersion string
	Model         string
}

// errCompactionOff is returned when the tenant policy disables compaction.
var errCompactionOff = errors.New("compact: compaction is disabled by policy")

// MinTargetTokens and MaxTargetTokens bound what a compaction may be asked for.
const (
	MinTargetTokens = 1024
	MaxTargetTokens = 28000
)

// errHistoryChanged reports that an event was redacted after it was summarized.
var errHistoryChanged = errors.New("compact: the session was changed by a forget")

// Compact writes compaction pre/post events for the session and bumps the cold
// epoch exactly once. It never deletes source events.
func Compact(ctx context.Context, st CompactionStore, scope domain.Scope, sessionID string, target int) (CompactResult, error) {
	return CompactWith(ctx, st, scope, sessionID, target, Heuristic{})
}

// CompactWith compacts with the given summarizer. The model call happens before
// the session lock and outside any transaction; the lock only serializes the
// generation allocation and the two event appends, so two concurrent compactions
// cannot both claim the same generation.
func CompactWith(ctx context.Context, st CompactionStore, scope domain.Scope, sessionID string, target int, summ Summarizer) (CompactResult, error) {
	if target < MinTargetTokens || target > MaxTargetTokens {
		return CompactResult{}, fmt.Errorf("compact: target_tokens must be %d..%d", MinTargetTokens, MaxTargetTokens)
	}
	if summ == nil {
		summ = Heuristic{}
	}
	// A forget that lands between the summary and the lock would come back to
	// life inside the summary, so the summary is then written again without it.
	for attempt := 0; ; attempt++ {
		res, err := compactOnce(ctx, st, scope, sessionID, target, summ)
		if errors.Is(err, errHistoryChanged) && attempt < 2 {
			continue
		}
		return res, err
	}
}

func compactOnce(ctx context.Context, st CompactionStore, scope domain.Scope, sessionID string, target int, summ Summarizer) (CompactResult, error) {
	sess, err := st.GetSession(ctx, scope, sessionID)
	if err != nil {
		return CompactResult{}, err
	}
	events, err := st.EventsBySession(ctx, scope, sessionID)
	if err != nil {
		return CompactResult{}, err
	}
	lastSeq := sess.LastSeq
	if n := len(events); n > 0 && events[n-1].Seq != nil && *events[n-1].Seq > lastSeq {
		// A turn arrived between the two reads: the summary covers it too.
		lastSeq = *events[n-1].Seq
	}
	tokensBefore := countTokens(events)

	// The model call is the only slow step and it holds no lock and no tx.
	sum := summ.Summarize(ctx, scope, events, target)
	if strings.TrimSpace(sum.Text) == "" {
		text, tok := Summarize(events, target)
		sum = Summary{Text: text, Tokens: tok, Model: "heuristic"}
	}

	var (
		gen  int
		cold int64
	)
	err = st.WithSessionLock(ctx, scope, sessionID, func(tx CompactionTx) error {
		max, err := tx.MaxCompactionGeneration(ctx, sessionID)
		if err != nil {
			return err
		}
		gen = max + 1
		// Re-read inside the lock: another compactor may have run between the
		// summary and the lock.
		latest, err := tx.EventsBySession(ctx, sessionID)
		if err != nil {
			return err
		}
		if contentChanged(events, latest) {
			return errHistoryChanged
		}
		if !covered(latest, lastSeq) {
			pre := baseEvent(scope, sessionID, event.KindCompaction)
			pre.Compaction = &event.Compaction{
				Phase:          "pre",
				Actor:          "hub",
				Trigger:        "threshold",
				Capture:        "synchronous",
				Strategy:       "hub",
				TokensBefore:   int64p(int64(tokensBefore)),
				CoveredFromSeq: int64p(0),
				CoveredToSeq:   int64p(lastSeq),
			}
			if err := tx.AppendEvents(ctx, []event.Event{pre}); err != nil {
				return fmt.Errorf("compact: write pre: %w", err)
			}
		}
		summary := sum.Text
		post := baseEvent(scope, sessionID, event.KindCompaction)
		post.Content = &summary
		post.Compaction = &event.Compaction{
			Phase:          "post",
			Actor:          "hub",
			Trigger:        "threshold",
			Capture:        "synchronous",
			Strategy:       "hub",
			Summary:        &summary,
			Generation:     &gen,
			TokensBefore:   int64p(int64(tokensBefore)),
			TokensAfter:    int64p(int64(sum.Tokens)),
			CoveredFromSeq: int64p(0),
			CoveredToSeq:   int64p(lastSeq),
		}
		if err := tx.AppendEvents(ctx, []event.Event{post}); err != nil {
			return fmt.Errorf("compact: write post: %w", err)
		}
		return tx.BumpCold(ctx)
	})
	if err != nil {
		return CompactResult{}, err
	}
	if cold, _, err = st.Epochs(ctx, scope); err != nil {
		return CompactResult{}, err
	}
	return CompactResult{
		Summary:       sum.Text,
		Generation:    gen,
		Tokens:        sum.Tokens,
		FromSeq:       0,
		ToSeq:         lastSeq,
		EpochCold:     cold,
		Strategy:      "hub",
		Degraded:      sum.Degraded,
		PromptVersion: sum.PromptVersion,
		Model:         sum.Model,
	}, nil
}

// Truncate drops the oldest history from the context projection without asking a
// model. It still writes an append-only generation: the journal keeps every
// event, the compaction event records which prefix the packer must skip.
func Truncate(ctx context.Context, st CompactionStore, scope domain.Scope, sessionID string, target int) (CompactResult, error) {
	if target < MinTargetTokens || target > MaxTargetTokens {
		return CompactResult{}, fmt.Errorf("compact: target_tokens must be %d..%d", MinTargetTokens, MaxTargetTokens)
	}
	// GetSession validates tenancy and existence before the journal read.
	if _, err := st.GetSession(ctx, scope, sessionID); err != nil {
		return CompactResult{}, err
	}
	events, err := st.EventsBySession(ctx, scope, sessionID)
	if err != nil {
		return CompactResult{}, err
	}

	// Walk newest to oldest, keeping events until the target is spent. The
	// boundary is the first event that did not fit.
	kept := 0
	cut := int64(0)
	for i := len(events) - 1; i >= 0; i-- {
		n := 0
		if events[i].Content != nil {
			n = tokens.Estimate(*events[i].Content)
		}
		if kept+n > target {
			if events[i].Seq != nil {
				cut = *events[i].Seq
			}
			break
		}
		kept += n
	}

	var (
		gen  int
		cold int64
	)
	err = st.WithSessionLock(ctx, scope, sessionID, func(tx CompactionTx) error {
		max, err := tx.MaxCompactionGeneration(ctx, sessionID)
		if err != nil {
			return err
		}
		gen = max + 1
		post := baseEvent(scope, sessionID, event.KindCompaction)
		empty := ""
		post.Content = &empty
		post.Compaction = &event.Compaction{
			Phase:          "post",
			Actor:          "hub",
			Trigger:        "threshold",
			Capture:        "synchronous",
			Strategy:       "truncate",
			Generation:     &gen,
			TokensAfter:    int64p(int64(kept)),
			CoveredFromSeq: int64p(0),
			CoveredToSeq:   int64p(cut),
		}
		if err := tx.AppendEvents(ctx, []event.Event{post}); err != nil {
			return fmt.Errorf("compact: write truncate: %w", err)
		}
		return tx.BumpCold(ctx)
	})
	if err != nil {
		return CompactResult{}, err
	}
	if cold, _, err = st.Epochs(ctx, scope); err != nil {
		return CompactResult{}, err
	}
	return CompactResult{
		Generation: gen,
		Tokens:     kept,
		FromSeq:    0,
		ToSeq:      cut,
		EpochCold:  cold,
		Strategy:   "truncate",
	}, nil
}

func countTokens(events []event.Event) int {
	n := 0
	for i := range events {
		if events[i].Content != nil {
			n += tokens.Estimate(*events[i].Content)
		}
	}
	return n
}

// contentChanged reports whether an event no longer says what was summarized.
func contentChanged(before, now []event.Event) bool {
	text := make(map[string]string, len(now))
	for i := range now {
		if now[i].Content != nil {
			text[now[i].EventID] = *now[i].Content
		}
	}
	for i := range before {
		if before[i].Content != nil && text[before[i].EventID] != *before[i].Content {
			return true
		}
	}
	return false
}

// covered reports whether a compaction pre event already covers every seq.
func covered(events []event.Event, lastSeq int64) bool {
	for i := range events {
		c := events[i].Compaction
		if events[i].Kind != event.KindCompaction || c == nil || c.Phase != "pre" {
			continue
		}
		if c.CoveredFromSeq != nil && c.CoveredToSeq != nil &&
			*c.CoveredFromSeq == 0 && *c.CoveredToSeq >= lastSeq {
			return true
		}
	}
	return false
}

// Summarize builds a deterministic extractive summary: the first sentence of the
// newest user and assistant turns that fit the token target, in the order they
// were said, then tool statistics.
func Summarize(events []event.Event, target int) (string, int) {
	var lines []string
	used, tools := 0, 0
	full := false
	var first, last time.Time
	for i := len(events) - 1; i >= 0; i-- {
		ev := &events[i]
		if ev.Kind == event.KindToolCall || ev.Kind == event.KindToolResult {
			tools++
			continue
		}
		if !spoken(ev) {
			continue
		}
		if t, err := time.Parse(time.RFC3339Nano, ev.Ts); err == nil {
			first = t
			if last.IsZero() {
				last = t
			}
		}
		if full {
			continue
		}
		line := "- " + firstSentence(*ev.Content, 200)
		n := tokens.Estimate(line)
		if used+n > target && len(lines) > 0 {
			full = true
			continue
		}
		lines = append(lines, line)
		used += n
	}
	slices.Reverse(lines)
	if len(lines) == 0 {
		lines = append(lines, "- The session has no conversation content.")
	}
	if tools > 0 {
		lines = append(lines, fmt.Sprintf("- %d tool event.", tools))
	}
	if !first.IsZero() {
		lines = append(lines, fmt.Sprintf("- Time range: %s → %s.",
			first.UTC().Format(time.RFC3339), last.UTC().Format(time.RFC3339)))
	}
	out := strings.Join(lines, "\n")
	return out, tokens.Estimate(out)
}

func firstSentence(s string, maxRunes int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
	if s == "" {
		return ""
	}
	cut := len(s)
	for _, sep := range []string{"\n", ". ", "。", "! ", "? "} {
		if i := strings.Index(s, sep); i >= 0 && i < cut {
			cut = i
		}
	}
	s = strings.TrimSpace(s[:cut])
	if utf8.RuneCountInString(s) > maxRunes {
		runes := []rune(s)
		s = string(runes[:maxRunes])
	}
	return s
}

func baseEvent(scope domain.Scope, sessionID string, kind event.Kind) event.Event {
	agent := scope.AgentID
	if agent == "" {
		// Hub-written events carry the hub's own agent id; the row is
		// registered on first use like any other agent.
		agent = "onemem"
	}
	zero := event.ZeroBranchID
	return event.Event{
		SchemaVersion: 1,
		EventID:       uuid.Must(uuid.NewV7()).String(),
		TenantID:      scope.TenantID,
		UserID:        scope.UserID,
		AgentID:       agent,
		SessionID:     sessionID,
		BranchID:      zero,
		Ts:            time.Now().UTC().Format(time.RFC3339Nano),
		Kind:          kind,
		Provenance: event.Provenance{
			Adapter:        event.HubCompactor,
			AdapterVersion: "0.0.1",
		},
	}
}

func int64p(v int64) *int64 { return &v }
