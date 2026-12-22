// Package mcp exposes OneMem as a Model Context Protocol server.
//
// The server is a thin, deliberately narrow surface over the same HTTP API the
// adapters use. Its tools can write notes and propose decisions, recall memory,
// and forget. Two rules are enforced here rather than left to the model:
//
//   - A decision is always stored as proposed. Confirming one (or running a
//     real forget) requires the human behind the host to accept an
//     elicitation, so an injected instruction cannot do it.
//   - forget defaults to a dry run. The model cannot set dry_run; it can only
//     ask, and the host must forward the question to the user.
package mcp

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/pkg/onemem"
)

// Backend is the slice of the memory API the tools need. It is an interface so
// tests can drive the handlers without a hub.
type Backend interface {
	Remember(ctx context.Context, events []onemem.Event) (onemem.Receipt, error)
	Recall(ctx context.Context, req onemem.RecallRequest) (onemem.RecallResponse, error)
	Forget(ctx context.Context, req onemem.ForgetRequest) (onemem.ForgetResult, error)
}

// Options configures the server.
type Options struct {
	Backend  Backend
	TenantID string
	UserID   string
	AgentID  string
	Version  string
	// SessionTimeout bounds the best-effort session_end on shutdown.
	SessionTimeout time.Duration
}

// Server holds the tool state: one session per process, so a note and a
// decision written minutes apart still land in the same session turn stream.
type Server struct {
	be        Backend
	tenantID  string
	userID    string
	agentID   string
	version   string
	timeout   time.Duration
	mu        sync.Mutex
	sessionID string
}

// New builds the tool server.
func New(opts Options) *Server {
	if opts.AgentID == "" {
		opts.AgentID = "mcp"
	}
	if opts.Version == "" {
		opts.Version = "dev"
	}
	if opts.SessionTimeout <= 0 {
		opts.SessionTimeout = 2 * time.Second
	}
	return &Server{
		be:       opts.Backend,
		tenantID: opts.TenantID,
		userID:   opts.UserID,
		agentID:  opts.AgentID,
		version:  opts.Version,
		timeout:  opts.SessionTimeout,
	}
}

// MCP returns the protocol server with its five tools registered.
func (s *Server) MCP() *mcpsdk.Server {
	srv := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "onemem", Version: s.version}, &mcpsdk.ServerOptions{
		Instructions: "OneMem memory tools. Use recall before answering questions about past work. " +
			"Use retain to record conversation messages (facts are extracted from them later), " +
			"note to store a durable fact and decision to propose one. These tools never confirm a " +
			"decision or forget memory on their own: the user must accept a confirmation prompt.",
	})
	addRetainTool(srv, s)
	addNoteTool(srv, s)
	addDecisionTool(srv, s)
	addRecallTool(srv, s)
	addForgetTool(srv, s)
	return srv
}

// Run serves the tools on stdin/stdout until the context is cancelled.
func (s *Server) Run(ctx context.Context) error {
	err := s.MCP().Run(ctx, &mcpsdk.StdioTransport{})
	// Best effort: close the session so the hub sees a bounded session rather
	// than one that never ends. The process is exiting either way.
	s.endSession(context.WithoutCancel(ctx))
	return err
}

// endSession writes the process session's end event, if a session exists.
func (s *Server) endSession(ctx context.Context) {
	s.mu.Lock()
	sessionID := s.sessionID
	s.sessionID = ""
	s.mu.Unlock()
	if sessionID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	content := "mcp session ended"
	reason := "other"
	_, _ = s.be.Remember(ctx, []onemem.Event{s.newEvent(sessionID, event.KindSessionEnd, func(ev *onemem.Event) {
		ev.Session = &event.Session{Reason: reason}
		ev.Content = &content
	})})
}

// appendEvent writes one event, starting a hub session first when this process
// has not written anything yet.
func (s *Server) appendEvent(ctx context.Context, ev func(hostSessionID string) onemem.Event) (onemem.Receipt, string, error) {
	return s.appendEvents(ctx, func(sessionID string) []onemem.Event { return []onemem.Event{ev(sessionID)} })
}

// appendEvents writes several events of this process session in one batch.
func (s *Server) appendEvents(ctx context.Context, build func(hostSessionID string) []onemem.Event) (onemem.Receipt, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var batch []onemem.Event
	if s.sessionID == "" {
		s.sessionID = uuid.Must(uuid.NewV7()).String()
		batch = append(batch, s.newEvent(s.sessionID, event.KindSessionStart, func(ev *onemem.Event) {
			ev.Session = &event.Session{Source: event.SourceStartup}
		}))
	}
	started := len(batch) == 1
	batch = append(batch, build(s.sessionID)...)
	rec, err := s.be.Remember(ctx, batch)
	if err != nil {
		if started {
			// The session_start never landed; retry from scratch next call.
			s.sessionID = ""
		}
		return onemem.Receipt{}, "", err
	}
	return rec, s.sessionID, nil
}

// newEvent fills the envelope fields every tool event shares.
func (s *Server) newEvent(sessionID string, kind event.Kind, mutate func(*onemem.Event)) onemem.Event {
	ev := onemem.Event{
		SchemaVersion: 1,
		EventID:       uuid.Must(uuid.NewV7()).String(),
		SessionID:     sessionID,
		BranchID:      event.ZeroBranchID,
		Ts:            time.Now().UTC().Format(time.RFC3339Nano),
		Kind:          kind,
		TenantID:      s.tenantID,
		UserID:        s.userID,
		AgentID:       s.agentID,
		// The hub requires "<agent>/<surface>", like "my-agent/mcp".
		Provenance: event.Provenance{Adapter: s.agentID + "/mcp", AdapterVersion: s.version},
	}
	if mutate != nil {
		mutate(&ev)
	}
	return ev
}

// lastAccepted returns the last stored event ID and sequence of a receipt.
func lastAccepted(rec onemem.Receipt) (string, int64) {
	if len(rec.Accepted) == 0 {
		return "", 0
	}
	last := rec.Accepted[len(rec.Accepted)-1]
	return last.EventID, last.Seq
}

// scopeHint turns a scope rejection into an actionable message. The hub checks
// scopes, so this only rewrites the error the model sees.
func scopeHint(err error) error {
	if onemem.Code(err) != "insufficient_scope" {
		return err
	}
	return fmt.Errorf("%w\nhint: the token needs memory.write plus memory.curate for note and decision; "+
		"mint one with: onemem identity token --scopes memory.read,memory.write,memory.curate", err)
}

// errNotConfirmed is returned when the human declines or the host cannot ask.
var errNotConfirmed = errors.New("not confirmed by the user")
