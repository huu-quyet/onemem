package onemem

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestClientSendsTokenAndDecodesReceipt(t *testing.T) {
	var gotPath, gotAuth, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		gotBody = string(raw)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"accepted":[{"event_id":"e1","seq":7}],"duplicates":[],"received_at":"2026-01-02T03:04:05Z","request_id":"r1"}`))
	}))
	defer srv.Close()

	c, err := NewClient(srv.URL, "tok", WithTimeout(2*time.Second))
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	rec, err := c.Remember(context.Background(), nil)
	if err != nil {
		t.Fatalf("remember: %v", err)
	}
	if gotPath != "/v1/events" {
		t.Errorf("path = %q", gotPath)
	}
	if gotAuth != "Bearer tok" {
		t.Errorf("auth = %q", gotAuth)
	}
	if !strings.Contains(gotBody, `"events":[]`) {
		t.Errorf("body = %q", gotBody)
	}
	if len(rec.Accepted) != 1 || rec.Accepted[0].Seq != 7 || rec.RequestID != "r1" {
		t.Errorf("receipt = %+v", rec)
	}
}

func TestClientDecodesErrorCode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"insufficient_scope","message":"missing scope memory.curate","request_id":"r2"}}`))
	}))
	defer srv.Close()

	c, err := NewClient(srv.URL, "tok")
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Compact(context.Background(), CompactRequest{SessionID: "s1"})
	if err == nil {
		t.Fatal("expected error")
	}
	if Code(err) != "insufficient_scope" {
		t.Fatalf("code = %q", Code(err))
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusForbidden || apiErr.RequestID != "r2" {
		t.Fatalf("err = %+v", err)
	}
	if !strings.Contains(err.Error(), "missing scope memory.curate") {
		t.Fatalf("message lost: %v", err)
	}
}

func TestClientUnreachableIsTyped(t *testing.T) {
	c, err := NewClient("http://127.0.0.1:1", "tok", WithTimeout(200*time.Millisecond), WithRetry(NoRetry))
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Recall(context.Background(), RecallRequest{Query: "x"})
	if Code(err) != "hub_unreachable" {
		t.Fatalf("code = %q, err = %v", Code(err), err)
	}
	if !errors.Is(err, ErrUnavailable) || !IsRetryable(err) {
		t.Fatalf("unreachable must classify as unavailable and retryable: %v", err)
	}
}

func TestClientProfileReadsProfileEndpoint(t *testing.T) {
	var gotMethod, gotURI string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotURI = r.Method, r.URL.RequestURI()
		_, _ = w.Write([]byte(`{"profile":{"id":"p1","version":3,"content":{"lang":"go"},"rendered":"User prefers Go.","token_count":4,"source_event_ids":["e1"],"updated_at":"2026-01-02T03:04:05Z"},"request_id":"r3"}`))
	}))
	defer srv.Close()

	c, _ := NewClient(srv.URL, "tok")
	p, err := c.Profile(context.Background(), "claude-code")
	if err != nil {
		t.Fatalf("profile: %v", err)
	}
	if gotMethod != http.MethodGet || gotURI != "/v1/profile?agent_id=claude-code" {
		t.Fatalf("request = %s %s", gotMethod, gotURI)
	}
	if p.ID != "p1" || p.Version != 3 || p.Rendered != "User prefers Go." || p.TokenCount != 4 ||
		len(p.SourceEventIDs) != 1 || p.RequestID != "r3" || string(p.Content) != `{"lang":"go"}` {
		t.Fatalf("profile = %+v", p)
	}
}

func TestClientProfileMissingIsNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":"profile_not_found","message":"no active profile","request_id":"r4"}}`))
	}))
	defer srv.Close()
	c, _ := NewClient(srv.URL, "tok")
	_, err := c.Profile(context.Background(), "")
	if !IsNotFound(err) || Code(err) != "profile_not_found" {
		t.Fatalf("err = %v", err)
	}
}

func TestNewClientRejectsBadURL(t *testing.T) {
	if _, err := NewClient("ftp://example.com", ""); err == nil {
		t.Fatal("expected scheme error")
	}
	if _, err := NewClient("http:///path", ""); err == nil {
		t.Fatal("expected host error")
	}
}
