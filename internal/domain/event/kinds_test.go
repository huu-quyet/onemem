package event_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain/event"
)

func baseEvent(k event.Kind) *event.Event {
	return &event.Event{
		SchemaVersion: 1,
		EventID:       "0190f3a2-0001-7c4e-9b21-000000000001",
		TenantID:      "00000000-0000-0000-0000-000000000001",
		UserID:        "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c02",
		AgentID:       "codex",
		SessionID:     "0190f3a2-1000-7c4e-9b21-000000000001",
		Ts:            time.Now().UTC().Format(time.RFC3339Nano),
		Kind:          k,
		Provenance:    event.Provenance{Adapter: "codex/hook"},
	}
}

func TestKindRules(t *testing.T) {
	cases := []struct {
		name   string
		kind   event.Kind
		mutate func(*event.Event)
		code   string
	}{
		{
			name: "fork without parent",
			kind: event.KindSessionStart,
			mutate: func(ev *event.Event) {
				ev.Session = &event.Session{Source: event.SourceFork}
			},
			code: event.CodeMissingField,
		},
		{
			name: "session end without reason",
			kind: event.KindSessionEnd,
			mutate: func(ev *event.Event) {
				ev.Session = &event.Session{}
			},
			code: event.CodeMissingField,
		},
		{
			name: "turn without role",
			kind: event.KindTurn,
			mutate: func(ev *event.Event) {
				ev.Content = strPtr("hello")
			},
			code: event.CodeMissingField,
		},
		{
			name: "tool call oversized input",
			kind: event.KindToolCall,
			mutate: func(ev *event.Event) {
				ev.Tool = &event.Tool{CallID: "c1", Name: "shell", Input: []byte(strings.Repeat("a", 33*1024))}
			},
			code: event.CodeInvalidField,
		},
		{
			name: "tool result failed without error",
			kind: event.KindToolResult,
			mutate: func(ev *event.Event) {
				ok := false
				ev.Tool = &event.Tool{CallID: "c1", Name: "shell", OK: &ok}
				ev.Content = strPtr("boom")
			},
			code: event.CodeMissingField,
		},
		{
			name: "compaction pre without tokens",
			kind: event.KindCompaction,
			mutate: func(ev *event.Event) {
				from, to := int64(0), int64(3)
				ev.Compaction = &event.Compaction{Phase: "pre", Actor: "host", Trigger: "auto", CoveredFromSeq: &from, CoveredToSeq: &to}
			},
			code: event.CodeMissingField,
		},
		{
			name: "note too many tags",
			kind: event.KindNote,
			mutate: func(ev *event.Event) {
				ev.Content = strPtr("note")
				tags := make([]string, 33)
				for i := range tags {
					tags[i] = "t"
				}
				ev.Note = &event.Note{Tags: tags}
			},
			code: event.CodeInvalidField,
		},
		{
			name: "decision unknown status",
			kind: event.KindDecision,
			mutate: func(ev *event.Event) {
				ev.Content = strPtr("use pgvector")
				ev.Decision = &event.Decision{Status: "maybe"}
			},
			code: event.CodeInvalidField,
		},
		{
			// Any agent id that matches the pattern is accepted; only a
			// malformed one is refused.
			name: "malformed agent id",
			kind: event.KindNote,
			mutate: func(ev *event.Event) {
				ev.Content = strPtr("note")
				ev.AgentID = "Cursor_AI"
			},
			code: event.CodeInvalidField,
		},
		{
			name: "bad extra key",
			kind: event.KindNote,
			mutate: func(ev *event.Event) {
				ev.Content = strPtr("note")
				ev.Extra = map[string]json.RawMessage{"bad": json.RawMessage(`"x"`)}
			},
			code: event.CodeInvalidField,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev := baseEvent(tc.kind)
			tc.mutate(ev)
			err := ev.Validate(event.Options{Replay: true})
			if err == nil {
				t.Fatal("expected validation error")
			}
			ve, ok := err.(*event.Error)
			if !ok {
				t.Fatalf("expected *event.Error, got %T", err)
			}
			if ve.Code != tc.code {
				t.Fatalf("code = %s want %s (%v)", ve.Code, tc.code, ve)
			}
		})
	}
}

func TestParseRejectsSecret(t *testing.T) {
	fixtures := loadFixtures(t)
	var m map[string]any
	unmarshal(t, mustJSON(t, fixtures["event-note.json"]), &m)
	m["content"] = "token ghp_" + strings.Repeat("z", 24)
	_, err := event.Parse(mustJSON(t, m), event.Options{Replay: true})
	ve, ok := err.(*event.Error)
	if !ok || ve.Code != event.CodeSecretDetected {
		t.Fatalf("want secret_detected, got %v", err)
	}
}
