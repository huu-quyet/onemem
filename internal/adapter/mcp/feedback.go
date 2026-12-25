package mcp

import (
	"context"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/huu-quyet/onemem/pkg/onemem"
)

// feedbackIn is the feedback tool's arguments.
type feedbackIn struct {
	TraceID string   `json:"trace_id" jsonschema:"trace_id of the recall being judged"`
	ItemIDs []string `json:"item_ids,omitempty" jsonschema:"ids of the judged items; leave out to judge the whole answer"`
	Verdict string   `json:"verdict" jsonschema:"useful, irrelevant (not about the question), wrong (never true) or outdated (no longer true)"`
}

type feedbackOut struct {
	Recorded bool `json:"recorded"`
}

func addFeedbackTool(srv *mcpsdk.Server, s *Server) {
	mcpsdk.AddTool(srv, &mcpsdk.Tool{
		Name:  "feedback",
		Title: "Judge a recall",
		Description: "Say whether what recall returned helped. Use it when a memory turned out wrong or outdated, or " +
			"clearly decided the answer. It removes nothing: use forget or a new note to correct a memory.",
	}, func(ctx context.Context, _ *mcpsdk.CallToolRequest, in feedbackIn) (*mcpsdk.CallToolResult, feedbackOut, error) {
		err := s.be.Feedback(ctx, onemem.FeedbackRequest{TraceID: in.TraceID, ItemIDs: in.ItemIDs, Verdict: in.Verdict})
		return nil, feedbackOut{Recorded: err == nil}, err
	})
}
