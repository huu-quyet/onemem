package httpserver

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/cache"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/domain/llm"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/usecase/memory"
)

// waitingChatter answers when it is released.
type waitingChatter struct{ release chan struct{} }

func (waitingChatter) Model() string { return "waiting" }
func (w waitingChatter) Chat(ctx context.Context, _ llm.ChatRequest) (llm.ChatResponse, error) {
	select {
	case <-w.release:
	case <-ctx.Done():
	}
	return llm.ChatResponse{Text: "- done"}, nil
}

func TestCompactionJobBelongsToItsUser(t *testing.T) {
	src := &switchableSource{}
	src.set(t, func(p *policy.Policy) { p.Compaction.Mode = "hub" })
	chat := waitingChatter{release: make(chan struct{})}
	var srv *Server
	ts, _ := newTestServerAt(t, cache.NewNop(), 0, func(s *Server) {
		srv = s
		s.WithTenantPolicies(src, 0)
		s.WithSummarizer(&memory.LLM{Chatter: chat})
	})
	postEventsJSON(t, ts, eventsBody(t, claudeFixtures(t)))
	body := `{"session_id":"` + claudeSession + `","target_tokens":2000}`

	_, first := postWithKey(t, ts, "/v1/compact", "k1", body)
	resp, second := postWithKey(t, ts, "/v1/compact", "k1", body)
	id, _ := first["job_id"].(string)
	if id == "" || second["job_id"] != id {
		t.Fatalf("a retry got job %v, want %q", second["job_id"], id)
	}
	if resp.Header.Get("Idempotency-Replayed") != "" {
		t.Fatal("a 202 was stored: after a restart it would name a job that is gone")
	}
	owner := domain.Scope{TenantID: auth.SeedTenantID, UserID: auth.SeedUserID}
	if _, ok := srv.compactions.Get(owner, id); !ok {
		t.Fatal("the owner cannot read the job")
	}
	for name, scope := range map[string]domain.Scope{
		"tenant": {TenantID: uuid.NewString(), UserID: auth.SeedUserID},
		"user":   {TenantID: auth.SeedTenantID, UserID: uuid.NewString()},
	} {
		if _, ok := srv.compactions.Get(scope, id); ok {
			t.Errorf("another %s reads the job", name)
		}
	}
	close(chat.release)
	if err := srv.compactions.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestCompactionQueueIsBounded(t *testing.T) {
	q := newCompactionJobs(1)
	scope := domain.Scope{TenantID: auth.SeedTenantID, UserID: auth.SeedUserID}
	for range maxCompactionJobs {
		id := event.NewUUIDv7()
		q.jobs[id] = &compactionJob{ID: id, SessionID: id, Status: compactionRunning}
	}
	if _, ok := q.Submit(nil, scope, "session", 2000, nil); ok {
		t.Fatal("the queue accepted more than its limit")
	}
}
