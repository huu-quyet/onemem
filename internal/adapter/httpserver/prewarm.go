package httpserver

import (
	"context"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/domain"
)

// prewarmTimeout bounds the background warm-up so a slow store cannot pile up
// goroutines behind repeated session starts.
const prewarmTimeout = 5 * time.Second

// prewarmAfterStart warms the caches for a freshly started or resumed session.
// It runs off the request path: the client gets its receipt without waiting.
func (s *Server) prewarmAfterStart(p auth.Principal, agentID, sessionID string) {
	if !s.recall.Cached() {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), prewarmTimeout)
		defer cancel()
		scope := domain.Scope{TenantID: p.TenantID, UserID: p.UserID, AgentID: agentID, SessionID: sessionID}
		s.recall.Prewarm(ctx, scope, s.policies.For(ctx, scope.TenantID))
	}()
}
