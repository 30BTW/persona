// Package foldadapt applies toolfold decisions to the assistant root package's proto.Tool lists. It is the
// proto-aware edge of the pure, standard-library toolfold decision library: toolfold never imports proto, while
// this package maps ordered tool names and per-tool sizes and writes the DeferLoading/WorkGuideTool marks onto a
// copy of the node's list. It computes only from its arguments, so it is a library layer (it may import the
// contract/proto wire types and the toolfold library). The unified MCP tool folding design is tracked in #23568.
//
//persona:layer library
package foldadapt

import (
	"slices"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
)

// Names returns the ordered tool names in the list.
func Names(tools []proto.Tool) []string {
	names := make([]string, len(tools))
	for i, t := range tools {
		names[i] = t.Name
	}
	return names
}

// Sizes measures each tool's compact {"name","description","inputSchema"} definition bytes, the unit the scene core
// byte budgets and the folding budget gate use.
func Sizes(tools []proto.Tool) map[string]int {
	sizes := make(map[string]int, len(tools))
	for _, t := range tools {
		sizes[t.Name] = toolfold.DefinitionBytes(t.Name, t.Description, t.InputSchema)
	}
	return sizes
}

// ApplyMarks copies the given list (the node's list may be shared) and applies the plan's per-index marks.
func ApplyMarks(tools []proto.Tool, plan toolfold.Plan) []proto.Tool {
	out := slices.Clone(tools)
	for i := range out {
		out[i].WorkGuideTool, out[i].DeferLoading = plan.WorkGuideAt(i), plan.DeferAt(i)
		out[i].PinnedLoading = plan.PinnedAt(i)
	}
	return out
}
