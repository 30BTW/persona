package taskworkspace

import (
	"context"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

func okrTools(store *okrStore, prompts modapi.PromptPort) []modapi.MCPTool {
	return []modapi.MCPTool{
		workspaceTool(prompts, "workspace_okr_get", func(ctx context.Context, _ modapi.ToolCall, _ string, in okrwire.DirectionQuery) (modapi.ToolResult, error) {
			return toolWorkspaceResult(store.board(ctx, in))
		}),
		workspaceTool(prompts, "workspace_okr_cycle_save", func(ctx context.Context, _ modapi.ToolCall, _ string, in okrwire.CycleSaveRequest) (modapi.ToolResult, error) {
			return toolWorkspaceResult(store.saveCycle(ctx, in))
		}),
		workspaceTool(prompts, "workspace_okr_observation_record", func(ctx context.Context, _ modapi.ToolCall, _ string, in okrwire.ObservationWriteRequest) (modapi.ToolResult, error) {
			return toolWorkspaceResult(store.recordObservation(ctx, in))
		}),
		workspaceTool(prompts, "workspace_okr_controls_set", func(ctx context.Context, _ modapi.ToolCall, _ string, in okrwire.ControlsPatch) (modapi.ToolResult, error) {
			return toolWorkspaceResult(store.setControls(ctx, in))
		}),
	}
}
