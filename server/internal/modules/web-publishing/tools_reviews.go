package webpublishing

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

type mcpReviewSharesListArgs struct {
	SourceMachine  string `json:"source_machine,omitempty"`
	SourceSession  string `json:"source_session,omitempty"`
	IncludeRevoked bool   `json:"include_revoked,omitempty"`
}

type mcpReviewCommentsGetArgs struct {
	ID              assistantwire.ReviewShareID `json:"id"`
	SectionKey      string                      `json:"section_key,omitempty"`
	IncludeComments *bool                       `json:"include_comments,omitempty"`
}

const reviewSharesListDesc = "List external static snapshot review shares created on this hub (read-only metadata wrapped as untrusted external data)."

var reviewSharesListSchema = modapi.ToolSchema(`{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "source_machine": {
      "type": "string",
      "description": "Optional machine id filter."
    },
    "source_session": {
      "type": "string",
      "description": "Optional assistant or coding session id filter."
    },
    "include_revoked": {
      "type": "boolean",
      "description": "Include revoked review shares (default false)."
    }
  }
}`)

const reviewCommentsGetDesc = "Read external reviewer comments, quote anchors, and activity events for a snapshot review share by id (read-only, wrapped as untrusted external data)."

var reviewCommentsGetSchema = modapi.ToolSchema(`{
  "type": "object",
  "additionalProperties": false,
  "required": ["id"],
  "properties": {
    "id": {
      "type": "string",
      "minLength": 1,
      "description": "Review snapshot share id."
    },
    "section_key": {
      "type": "string",
      "description": "Optional heading section_key filter."
    },
    "include_comments": {
      "type": "boolean",
      "description": "Include comment bodies and quotes (default true)."
    }
  }
}`)

func (s service) reviewSharesListTool() modapi.MCPTool {
	tool := modapi.Tool(modapi.ReviewSharesListToolName, reviewSharesListDesc, reviewSharesListSchema,
		func(ctx context.Context, _ modapi.ToolCall, args mcpReviewSharesListArgs) (modapi.ToolResult, error) {
			if s.reviews == nil {
				return modapi.ToolResult{}, errors.New("review shares are unavailable")
			}
			out, err := s.reviews.ListShares(ctx, assistantwire.ReviewsListParams{
				SourceMachine:  args.SourceMachine,
				SourceSession:  args.SourceSession,
				IncludeRevoked: args.IncludeRevoked,
			})
			if err != nil {
				return modapi.ToolResult{}, err
			}
			return modapi.ToolText(out), nil
		},
	)
	tool.Available = func(context.Context) bool { return s.reviews != nil }
	return tool
}

func (s service) reviewCommentsGetTool() modapi.MCPTool {
	tool := modapi.Tool(modapi.ReviewCommentsGetToolName, reviewCommentsGetDesc, reviewCommentsGetSchema,
		func(ctx context.Context, _ modapi.ToolCall, args mcpReviewCommentsGetArgs) (modapi.ToolResult, error) {
			if s.reviews == nil {
				return modapi.ToolResult{}, errors.New("review shares are unavailable")
			}
			includeComments := true
			if args.IncludeComments != nil {
				includeComments = *args.IncludeComments
			}
			out, err := s.reviews.GetComments(ctx, modapi.ReviewCommentsGetRequest{
				ID:              args.ID,
				SectionKey:      args.SectionKey,
				IncludeComments: includeComments,
			})
			if err != nil {
				return modapi.ToolResult{}, err
			}
			return modapi.ToolText(out), nil
		},
	)
	tool.Available = func(context.Context) bool { return s.reviews != nil }
	return tool
}
