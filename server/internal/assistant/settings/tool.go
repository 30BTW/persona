package settings

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// ToolName is the settings tool's identity in discovery and execution.
const ToolName = "persona_settings"

// Tool lists the owner catalogs or gives an action to its owner. The manager applies its own actions, including
// exact-grant handling, before the remaining actions are handed to the hub's original tool route.
func Tool(ctx context.Context, h toolHost, call assistantwire.ToolCall, action string, runManaged func() (proto.ToolResult, bool)) proto.ToolResult {
	if result, handled := devicePrefsTool(ctx, h, call, action); handled {
		return result
	}
	if action != "" && action != "list" {
		if result, handled := runManaged(); handled {
			return result
		}
		return h.RunHubSetting(ctx, call)
	}
	var filter assistantwire.SettingsFilter
	if err := json.Unmarshal(call.Arguments, &filter); err != nil {
		return proto.TextResult(fmt.Sprintf("invalid arguments: %v", err), true)
	}
	return listFilteredSettings(ctx, h, filter)
}
