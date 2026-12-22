// Package memory holds P0 memory operations that combine the event journal with
// projections: compaction today, and extraction/consolidation in later phases.
package memory

import (
	"context"
	"errors"
	"fmt"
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
	if target < 1024 || target > 28000 {
		return CompactResult{}, fmt.Errorf("compact: target_tokens must be 1024..28000")
	}
	if summ == nil {
		summ = Heuristic{}
	}
	sess, err := st.GetSession(ctx, scope, sessionID)
	if err != nil {
		return CompactResult{}, err
	}
	events, err := st.EventsBySession(ctx, scope, sessionID)
	if err != nil {
		return CompactResult{}, err
	}
	lastSeq := sess.LastSeq
	tokensBefore := countTokens(events)

	// The model call is the only slow step and it holds no lock and no tx.
	sum := summ.Summarize(ctx, events, target)
	if strings.TrimSpace(sum.Text) == "" {
		text, tok := Summarize(events, target)
		sum = Summary{Text: text, Tokens: tok, Model: "heuristic"}
	}

	var (
		gen  int
		cold int64
	)
	err = st.WithSessionLock(ctx, scope, sessionID, func() error {
		max, err := st.MaxCompactionGeneration(ctx, scope, sessionID)
		if err != nil {
			return err
		}
		gen = max + 1
		// Re-read inside the lock: another compactor may have run between the
		// summary and the lock.
		latest, err := st.EventsBySession(ctx, scope, sessionID)
		if err != nil {
			return err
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
			if _, err := st.AppendEvents(ctx, scope, []event.Event{pre}, false); err != nil {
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
		if _, err := st.AppendEvents(ctx, scope, []event.Event{post}, false); err != nil {
			return fmt.Errorf("compact: write post: %w", err)
		}
		return st.BumpCold(ctx, scope, 1)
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
	if target < 1024 || target > 28000 {
		return CompactResult{}, fmt.Errorf("compact: target_tokens must be 1024..28000")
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
	err = st.WithSessionLock(ctx, scope, sessionID, func() error {
		max, err := st.MaxCompactionGeneration(ctx, scope, sessionID)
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
		if _, err := st.AppendEvents(ctx, scope, []event.Event{post}, false); err != nil {
			return fmt.Errorf("compact: write truncate: %w", err)
		}
		return st.BumpCold(ctx, scope, 1)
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

// Summarize builds a deterministic extractive summary: first sentence of each
// user/assistant turn until the token target is reached, then tool statistics.
func Summarize(events []event.Event, target int) (string, int) {
	var b strings.Builder
	used := 0
	turns := 0
	tools := 0
	var first, last time.Time
	for i := range events {
		ev := &events[i]
		if ev.Kind == event.KindToolCall || ev.Kind == event.KindToolResult {
			tools++
			continue
		}
		if ev.Kind != event.KindTurn || ev.Role == "" || ev.Content == nil {
			continue
		}
		if ev.Role != event.RoleUser && ev.Role != event.RoleAssistant {
			continue
		}
		if first.IsZero() {
			if t, err := time.Parse(time.RFC3339Nano, ev.Ts); err == nil {
				first = t
			}
		}
		if t, err := time.Parse(time.RFC3339Nano, ev.Ts); err == nil {
			last = t
		}
		line := firstSentence(*ev.Content, 200)
		if line == "" {
			continue
		}
		prefix := "- "
		n := tokens.Estimate(prefix + line)
		if used+n > target && turns > 0 {
			break
		}
		b.WriteString(prefix)
		b.WriteString(line)
		b.WriteByte('\n')
		used += n
		turns++
	}
	if turns == 0 {
		b.WriteString("- The session has no conversation content.\n")
		used = tokens.Estimate(b.String())
	}
	if tools > 0 {
		fmt.Fprintf(&b, "- %d tool event.\n", tools)
	}
	if !first.IsZero() && !last.IsZero() {
		fmt.Fprintf(&b, "- Time range: %s → %s.\n",
			first.UTC().Format(time.RFC3339), last.UTC().Format(time.RFC3339))
	}
	out := strings.TrimSpace(b.String())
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
			Adapter:        "hub/compactor",
			AdapterVersion: "0.0.1",
		},
	}
}

func int64p(v int64) *int64 { return &v }
