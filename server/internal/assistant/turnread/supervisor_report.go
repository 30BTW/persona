package turnread

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
)

// SupervisorReport is what an Agent's report_to_supervisor call says; nil for any other item.
func SupervisorReport(it proto.Item) json.RawMessage {
	if it.Kind != proto.KindToolUse {
		return nil
	}
	name, args := compat.MCPToolIdentity(it.ToolName), it.ToolInput
	if inner, innerArgs, ok := compat.FoldInnerCall(it.ToolName, args); ok {
		name, args = inner, innerArgs
	}
	if name == "report_to_supervisor" {
		return args
	}
	return nil
}

// SupersededBlockingReport reports whether the turn executed non-report tools
// after its latest report_to_supervisor call, indicating later work superseded
// an earlier blocking or question report.
func SupersededBlockingReport(items []proto.Item) bool {
	laterTool := false
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if it.Kind != proto.KindToolUse {
			continue
		}
		if SupervisorReport(it) != nil {
			return laterTool
		}
		laterTool = true
	}
	return false
}
