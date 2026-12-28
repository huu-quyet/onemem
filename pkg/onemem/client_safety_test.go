package onemem

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// recordingHub keeps the requests it got. It answers 503 while lost > 0, as a
// proxy does when the hub stored the write but its reply never arrived.
type recordingHub struct {
	lost   int
	reply  string
	paths  []string
	bodies []string
	groups []string
}

func (h *recordingHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	h.paths = append(h.paths, r.URL.EscapedPath())
	h.bodies = append(h.bodies, string(raw))
	h.groups = append(h.groups, r.Header.Get("X-OneMem-Groups"))
	if h.lost > 0 {
		h.lost--
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	reply := h.reply
	if reply == "" {
		reply = "{}"
	}
	_, _ = io.WriteString(w, reply)
}

func recordingClient(t *testing.T, h *recordingHub, opts ...Option) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := NewClient(srv.URL, "tok", append([]Option{WithRetry(RetryPolicy{BaseDelay: time.Millisecond})}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestForUserSendsNothingForAMalformedID(t *testing.T) {
	ctx := context.Background()
	h := &recordingHub{}
	c := recordingClient(t, h)
	for _, ref := range []string{"", " 42", "42 ", "a b", "tên", "a\r\nb", strings.Repeat("x", 201)} {
		user := c.ForUser(ref)
		calls := map[string]func() error{
			"remember": func() error { _, err := user.Remember(ctx, nil); return err },
			"retain":   func() error { _, err := user.Retain(ctx, RetainRequest{Content: "x"}); return err },
			"recall":   func() error { _, err := user.Recall(ctx, RecallRequest{Query: "x"}); return err },
			"forget":   func() error { _, err := user.Forget(ctx, ForgetRequest{}); return err },
			"compact":  func() error { _, err := user.Compact(ctx, CompactRequest{}); return err },
			"job":      func() error { _, err := user.CompactionJob(ctx, "j"); return err },
			"profile":  func() error { _, err := user.Profile(ctx, ""); return err },
			"explore":  func() error { _, err := user.Explore(ctx, ExploreRequest{About: "x"}); return err },
			"habits":   func() error { _, err := user.Habits(ctx, HabitQuery{}); return err },
			"feedback": func() error { return user.Feedback(ctx, FeedbackRequest{}) },
		}
		for name, call := range calls {
			if err := call(); !errors.Is(err, ErrInvalid) {
				t.Errorf("ForUser(%q) %s: err = %v, want ErrInvalid", ref, name, err)
			}
		}
	}
	if len(h.paths) != 0 {
		t.Fatalf("a malformed user id reached the hub: %v", h.paths)
	}
	if _, err := c.ForUser("").ForUser("7:1").Recall(ctx, RecallRequest{Query: "x"}); err != nil {
		t.Fatalf("a valid id after a malformed one: %v", err)
	}
}

func TestForgetPreviewsUnlessToldOtherwise(t *testing.T) {
	h := &recordingHub{}
	c := recordingClient(t, h)
	before := time.Now()
	for _, sel := range []ForgetSelector{
		{EventIDs: []string{"e"}}, {FactIDs: []string{"f"}}, {SessionID: "s"}, {Query: "q"}, {Before: &before},
	} {
		h.bodies = nil
		for _, dryRun := range []*bool{nil, new(true), new(false)} {
			if _, err := c.Forget(context.Background(), ForgetRequest{Selector: sel, DryRun: dryRun}); err != nil {
				t.Fatal(err)
			}
		}
		for i, want := range []string{`"dry_run":true`, `"dry_run":true`, `"dry_run":false`} {
			if !strings.Contains(h.bodies[i], want) {
				t.Errorf("request %d = %s, want %s", i, h.bodies[i], want)
			}
		}
	}
}

func TestRetainRepeatsMessageIDsOnARetry(t *testing.T) {
	mine := []Message{{ID: "m-1", Role: "user", Content: "a"}, {Role: "assistant", Content: "b"}}
	for name, req := range map[string]RetainRequest{
		"content":  {Content: "I prefer short answers"},
		"messages": {Messages: mine},
	} {
		h := &recordingHub{lost: 1}
		if _, err := recordingClient(t, h).Retain(context.Background(), req); err != nil {
			t.Fatal(err)
		}
		if len(h.bodies) != 2 || h.bodies[0] != h.bodies[1] {
			t.Fatalf("%s: attempts = %v, want two equal ones", name, h.bodies)
		}
		var sent RetainRequest
		if err := json.Unmarshal([]byte(h.bodies[0]), &sent); err != nil {
			t.Fatal(err)
		}
		if sent.Content != "" || len(sent.Messages) == 0 {
			t.Fatalf("%s: sent %s, want messages only", name, h.bodies[0])
		}
		for _, m := range sent.Messages {
			if m.ID == "" || m.Role == "" {
				t.Errorf("%s: message without an id or a role: %s", name, h.bodies[0])
			}
		}
	}
	if mine[0].ID != "m-1" || mine[1].ID != "" {
		t.Fatalf("Retain changed the caller's messages: %+v", mine)
	}
}

func TestWithTimeoutLeavesTheCallersClientAlone(t *testing.T) {
	mine := &http.Client{Timeout: time.Minute}
	for _, opts := range [][]Option{
		{WithHTTPClient(mine), WithTimeout(time.Second)},
		{WithTimeout(time.Second), WithHTTPClient(mine)},
	} {
		c, err := NewClient("http://127.0.0.1:1", "", opts...)
		if err != nil {
			t.Fatal(err)
		}
		if mine.Timeout != time.Minute || c.hc != mine {
			t.Fatalf("caller's client = %+v, used %+v", mine, c.hc)
		}
	}
	c, _ := NewClient("http://127.0.0.1:1", "", WithTimeout(time.Second))
	if c.hc.Timeout != time.Second {
		t.Fatalf("timeout = %v", c.hc.Timeout)
	}
}

func TestRecallSendsTheScopeKey(t *testing.T) {
	h := &recordingHub{}
	if _, err := recordingClient(t, h).Recall(context.Background(), RecallRequest{Query: "q", ScopeKey: "prj_0123456789abcdef"}); err != nil {
		t.Fatal(err)
	}
	if want := `"scope":{"scope_key":"prj_0123456789abcdef"}`; !strings.Contains(h.bodies[0], want) {
		t.Fatalf("body = %s, want %s", h.bodies[0], want)
	}
}

func TestRecallSendsTheTurnAndTheRun(t *testing.T) {
	h := &recordingHub{}
	if _, err := recordingClient(t, h).Recall(context.Background(), RecallRequest{Query: "q", TurnID: "t-1", RunID: "r-1"}); err != nil {
		t.Fatal(err)
	}
	if want := `"turn_id":"t-1","run_id":"r-1"`; !strings.Contains(h.bodies[0], want) {
		t.Fatalf("body = %s, want %s", h.bodies[0], want)
	}
}

func TestCompactReportsAJobThatStillRuns(t *testing.T) {
	ctx := context.Background()
	h := &recordingHub{reply: `{"job_id":"cmp_a/b","status":"running","strategy":"hub","request_id":"r"}`}
	c := recordingClient(t, h)
	started, err := c.Compact(ctx, CompactRequest{SessionID: "s"})
	if err != nil || started.JobID != "cmp_a/b" || started.Status != "running" {
		t.Fatalf("compact = %+v, %v", started, err)
	}
	h.reply = `{"job_id":"cmp_a/b","session_id":"s","status":"done","created_at":"2026-01-02T03:04:05Z","generation":2,"tokens":9,"strategy":"hub","model":"m","degraded":["summary_timeout"],"request_id":"r"}`
	job, err := c.CompactionJob(ctx, started.JobID)
	if err != nil || job.Status != "done" || job.Generation != 2 || job.Model != "m" || len(job.Degraded) != 1 {
		t.Fatalf("job = %+v, %v", job, err)
	}
	if got := h.paths[1]; got != "/v1/compact/jobs/cmp_a%2Fb" {
		t.Fatalf("path = %s", got)
	}
}

func TestForUserSendsGroupsOfThatUserOnly(t *testing.T) {
	ctx := context.Background()
	h := &recordingHub{}
	c := recordingClient(t, h)
	alice := c.ForUser("alice", "/1/ORG1", "/1/ORG1/TEAM")
	for _, user := range []*Client{alice, alice.ForUser("bob"), c} {
		if _, err := user.Recall(ctx, RecallRequest{Query: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"/1/ORG1 /1/ORG1/TEAM", "", ""}; !slices.Equal(h.groups, want) {
		t.Errorf("groups sent = %q, want %q", h.groups, want)
	}
	if _, err := c.ForUser("alice", "/1", "two words").Recall(ctx, RecallRequest{Query: "x"}); !errors.Is(err, ErrInvalid) || len(h.groups) != 3 {
		t.Errorf("a malformed group: %v after %d requests", err, len(h.groups))
	}
}
