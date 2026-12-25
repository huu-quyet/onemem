package onemem_test

import (
	"context"
	"strings"
	"testing"

	. "github.com/huu-quyet/onemem/pkg/onemem"
)

// TestRetainThenRecall is the minimal integration any agent needs: retain
// plain messages under its own agent id, then recall them by session.
func TestRetainThenRecall(t *testing.T) {
	ctx := context.Background()
	e := newHTTPHub(t)

	got, err := e.Retain(ctx, RetainRequest{
		AgentID:   "any-framework",
		SessionID: "thread-7",
		Messages: []Message{
			{ID: "1", Role: "user", Content: "Our staging database is postgres 16 on port 55433"},
			{ID: "2", Role: "assistant", Content: "Noted: staging runs postgres 16 on 55433."},
		},
	})
	if err != nil {
		t.Fatalf("retain: %v", err)
	}
	if got.SessionID == "" || got.AgentID != "any-framework" || len(got.Accepted) != 3 {
		t.Fatalf("receipt = %+v, want a session id and 3 accepted events", got)
	}

	again, err := e.Retain(ctx, RetainRequest{AgentID: "any-framework", SessionID: "thread-7",
		Messages: []Message{{ID: "1", Role: "user", Content: "Our staging database is postgres 16 on port 55433"}}})
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if again.SessionID != got.SessionID || len(again.Accepted) != 0 {
		t.Fatalf("retry receipt = %+v, want the same session and nothing new", again)
	}

	res, err := e.Recall(ctx, RecallRequest{Query: "staging postgres port", SessionID: got.SessionID})
	if err != nil {
		t.Fatalf("recall: %v", err)
	}
	for _, it := range res.Items {
		if strings.Contains(it.Content, "55433") {
			return
		}
	}
	t.Fatalf("recall did not return the retained message: %+v", res.Items)
}
