package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// startEvalHub ingests one session (a turn and a note) through the real hub
// and returns it with the event ids of the turn and the note.
func startEvalHub(t *testing.T, lexical bool) (*hub, string, string) {
	t.Helper()
	ctx := context.Background()
	pol := policy.Default()
	pol.Retrieval.TopK = evalTopK
	r := &runner{opt: options{DSN: testpg.AdminDSN(t), WorkDir: t.TempDir(), LexicalBase: lexical, Policy: pol}}
	h, err := r.startHub(ctx, "lexical-test", 1)
	if err != nil {
		t.Fatalf("start hub: %v", err)
	}
	t.Cleanup(func() { _ = h.close(context.Background()) })

	session := hubSessionID("lexical-test", "s-1")
	start := newEvent(session, timeNowMinus(3))
	start.Kind = event.KindSessionStart
	start.Session = &event.Session{Source: event.SourceStartup}
	turnText := "The deploy script lives in tools/release and the garnet key is in vault"
	turn := newEvent(session, timeNowMinus(2))
	turn.Kind, turn.Role, turn.Content = event.KindTurn, event.RoleUser, &turnText
	noteText := "The garnet deploy key is stored in vault under ops/garnet"
	note := newEvent(session, timeNowMinus(1))
	note.Kind, note.Content, note.Note = event.KindNote, &noteText, &event.Note{Tags: []string{"eval"}}
	if err := h.postEvents(ctx, []event.Event{start, turn, note}); err != nil {
		t.Fatalf("ingest: %v", err)
	}
	return h, turn.EventID, note.EventID
}

// timeNowMinus returns a timestamp minutes in the past, inside the hub's
// accepted ingest window.
func timeNowMinus(minutes int) time.Time {
	return time.Now().UTC().Add(-time.Duration(minutes) * time.Minute).Truncate(time.Second)
}

func TestLexicalBaselineServesOnlyTheP0FactSource(t *testing.T) {
	h, turnID, noteID := startEvalHub(t, true)
	resp, err := h.recall(context.Background(), "garnet deploy key")
	if err != nil {
		t.Fatalf("recall: %v", err)
	}
	if len(resp.Items) == 0 {
		t.Fatal("lexical baseline found no fact for a query that matches the note")
	}
	for _, item := range resp.Items {
		if item.Kind == "event" {
			t.Fatalf("lexical baseline returned a journal item: %+v", item)
		}
		for _, id := range item.Provenance.EventIDs {
			if id == turnID {
				t.Fatalf("lexical baseline cited the raw turn %s", turnID)
			}
		}
	}
	if !strings.Contains(strings.Join(resp.Items[0].Provenance.EventIDs, ","), noteID) {
		t.Fatalf("top fact provenance = %v, want the note %s", resp.Items[0].Provenance.EventIDs, noteID)
	}
	if resp.Context.Tokens == 0 || !strings.Contains(resp.Context.Rendered, "garnet") {
		t.Fatalf("context = %+v, want the facts block", resp.Context)
	}
	// The fused hub reports its embedding degrade; the P0 path has no
	// embedding stage at all, so a degrade here means the wrapper was bypassed.
	if len(resp.Degraded) != 0 {
		t.Fatalf("degraded = %v: the request reached the fused handler", resp.Degraded)
	}
}

func TestDefaultRunUsesTheFusedHandler(t *testing.T) {
	h, _, _ := startEvalHub(t, false)
	resp, err := h.recall(context.Background(), "garnet deploy key")
	if err != nil {
		t.Fatalf("recall: %v", err)
	}
	if len(resp.Degraded) == 0 {
		t.Fatal("fused recall without an embedder reported no degrade; the lexical test's bypass check would be vacuous")
	}
}

func TestHardwareLabel(t *testing.T) {
	env := func(v string) func(string) string { return func(string) string { return v } }
	if got := hardwareLabel(env("")); got != "unspecified" {
		t.Fatalf("unset = %q", got)
	}
	if got := hardwareLabel(env("  RTX 4090 24GB / Ryzen 9 7950X ")); got != "RTX 4090 24GB / Ryzen 9 7950X" {
		t.Fatalf("label = %q", got)
	}
	if got := hardwareLabel(env(strings.Repeat("g", 500))); len([]rune(got)) != maxHardwareLabel {
		t.Fatalf("long label kept %d runes", len([]rune(got)))
	}
}
