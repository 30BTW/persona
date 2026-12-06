package secondopinion

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/wireids"
)

// mcpSecondOpinionArgs restricts MCP callers strictly to the 6 declared schema fields
// so DisallowUnknownFields rejects draft_tasks and lang on tool calls.
type mcpSecondOpinionArgs struct {
	Kind         modapi.SecondOpinionKind `json:"kind"`
	PlanID       assistantwire.PlanID     `json:"plan_id,omitempty"`
	TodoID       wireids.TodoID           `json:"todo_id,omitempty"`
	Focus        string                   `json:"focus,omitempty"`
	ContextFiles []string                 `json:"context_files,omitempty"`
	ForceRefresh bool                     `json:"force_refresh,omitempty"`
}

const secondOpinionToolDesc = "Request an independent, tool-free second opinion on a task plan or pending owner decision using the configured review.plan model. Advisory only (never auto-approves). Accepts kind 'plan' (with plan_id) or 'decision' (with todo_id); optional context_files requires a git worktree session and an allowlisted repo for the configured provider."

var secondOpinionToolSchema = modapi.ToolSchema(`{
  "type": "object",
  "additionalProperties": false,
  "required": ["kind"],
  "properties": {
    "kind": {
      "type": "string",
      "enum": ["plan", "decision"],
      "description": "What to review: 'plan' for a TaskPlan or 'decision' for a pending needs_user decision."
    },
    "plan_id": {
      "type": "string",
      "description": "Authoritative TaskPlan ID when kind is 'plan'."
    },
    "todo_id": {
      "type": "string",
      "description": "Authoritative Todo ID when kind is 'decision'."
    },
    "focus": {
      "type": "string",
      "description": "Optional focused risk or question for the independent reviewer to inspect."
    },
    "context_files": {
      "type": "array",
      "maxItems": 8,
      "items": { "type": "string" },
      "description": "Optional repository-relative git-tracked file paths (max 8) from the caller's git worktree; requires per-provider repo allowlist."
    },
    "force_refresh": {
      "type": "boolean",
      "description": "Bypass cached identical second opinion and re-run the reviewer (consumes quota)."
    }
  }
}`)

func (s service) mcpTool() modapi.MCPTool {
	tool := modapi.Tool(modapi.SecondOpinionToolName, secondOpinionToolDesc, secondOpinionToolSchema,
		func(ctx context.Context, call modapi.ToolCall, args mcpSecondOpinionArgs) (modapi.ToolResult, error) {
			if s.port == nil {
				return modapi.ToolResult{}, errors.New("second opinion service is unavailable")
			}
			res, err := s.port.Review(ctx, modapi.SecondOpinionCaller{
				MachineID: call.Machine,
				SessionID: call.Session,
				FromHTTP:  false,
			}, modapi.SecondOpinionRequest{
				Kind:         args.Kind,
				PlanID:       args.PlanID,
				TodoID:       args.TodoID,
				Focus:        args.Focus,
				ContextFiles: args.ContextFiles,
				ForceRefresh: args.ForceRefresh,
			})
			if err != nil {
				return modapi.ToolResult{}, err
			}
			raw, err := json.Marshal(res)
			if err != nil {
				return modapi.ToolResult{}, err
			}
			return modapi.ToolText(string(raw)), nil
		},
	)
	tool.Available = func(ctx context.Context) bool {
		return s.port != nil && s.port.Available(ctx)
	}
	return tool
}
