package mcp

import (
	"context"
	"errors"
	"strings"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/pkg/onemem"
)

// retainMessage is one message the retain tool records.
type retainMessage struct {
	Role    string `json:"role" jsonschema:"user, assistant, system or tool"`
	Content string `json:"content" jsonschema:"the message text"`
}

// retainIn is the retain tool's arguments.
type retainIn struct {
	Content  string          `json:"content,omitempty" jsonschema:"a single user message; use messages for several"`
	Messages []retainMessage `json:"messages,omitempty" jsonschema:"conversation messages in order"`
	Session  string          `json:"session_id,omitempty" jsonschema:"your id of this conversation; memories with the same id are shown together"`
}

// retainOut reports what was stored.
type retainOut struct {
	Accepted  int    `json:"accepted"`
	SessionID string `json:"session_id"`
}

// addRetainTool registers retain: conversation messages recorded as turns. It
// needs only memory.write, unlike note and decide, because a transcript is
// raw material: facts are extracted from it in the background and pass the
// hub's candidate review before they are recalled as facts.
func addRetainTool(srv *mcpsdk.Server, s *Server) {
	mcpsdk.AddTool(srv, &mcpsdk.Tool{
		Name:  "retain",
		Title: "Record conversation messages",
		Description: "Record conversation messages so the hub can extract memory from them later. Use it " +
			"for exchanges worth keeping; do not send secrets or credentials.",
	}, func(ctx context.Context, _ *mcpsdk.CallToolRequest, in retainIn) (*mcpsdk.CallToolResult, retainOut, error) {
		msgs := in.Messages
		if c := strings.TrimSpace(in.Content); c != "" {
			if len(msgs) > 0 {
				return nil, retainOut{}, errors.New("send content or messages, not both")
			}
			msgs = []retainMessage{{Role: string(event.RoleUser), Content: c}}
		}
		if len(msgs) == 0 {
			return nil, retainOut{}, errors.New("content or messages is required")
		}
		if len(msgs) > 99 {
			return nil, retainOut{}, errors.New("at most 99 messages per call")
		}
		for _, m := range msgs {
			if !event.Role(m.Role).Valid() {
				return nil, retainOut{}, errors.New("role must be user, assistant, system or tool")
			}
			if strings.TrimSpace(m.Content) == "" {
				return nil, retainOut{}, errors.New("every message needs content")
			}
		}
		rec, sessionID, err := s.appendEvents(ctx, in.Session, func(sessionID string) []onemem.Event {
			out := make([]onemem.Event, 0, len(msgs))
			for _, m := range msgs {
				content := m.Content
				role := event.Role(m.Role)
				out = append(out, s.newEvent(sessionID, event.KindTurn, func(ev *onemem.Event) {
					ev.Role = role
					ev.Content = &content
				}))
			}
			return out
		})
		if err != nil {
			return nil, retainOut{}, scopeHint(err)
		}
		return nil, retainOut{Accepted: len(msgs) - len(rec.Rejected), SessionID: sessionID}, nil
	})
}
