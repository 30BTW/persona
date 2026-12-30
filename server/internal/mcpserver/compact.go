package mcpserver

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/toolfold"
	"github.com/nwverse/persona/server/internal/toolschema"
)

const sotaBudgetKey = "persona/toolBudgetBytes"

func sotaMetaTools(lang string) []map[string]any {
	definitions := toolschema.SOTAMetaDefinitions(lang)
	tools := make([]map[string]any, 0, len(definitions))
	for _, definition := range definitions {
		tools = append(tools, map[string]any{"name": definition.Name, "description": definition.Description,
			"inputSchema": definition.InputSchema, "_meta": map[string]any{"anthropic/alwaysLoad": true}})
	}
	return tools
}

func definitionSize(tool map[string]any) int {
	return toolfold.WeightedDefinitionBytes(tool["name"].(string), tool["description"].(string), tool["inputSchema"].(json.RawMessage))
}

func sotaCatalog(ctx context.Context, snapshot toolSnapshot, scene toolfold.Scene, tools []map[string]any, loading []assistantwire.SOTALoadingHint) toolSnapshot {
	catalog := &sotaCatalogState{scene: scene, meta: sotaMetaTools(snapshot.ToolLanguage)}
	for _, tool := range catalog.meta {
		catalog.reserved += definitionSize(tool)
	}
	if snapshot.CodeMode {
		catalog.reserved += definitionSize(codeExecToolDef())
	}
	hints := make(map[string]assistantwire.SOTALoadingHint, len(loading))
	for _, hint := range loading {
		hints[hint.Name] = hint
	}
	seen := make(map[string]bool, len(tools))
	for _, tool := range tools {
		name := tool["name"].(string)
		if seen[name] {
			continue
		}
		seen[name] = true
		hint := hints[name]
		catalog.tools = append(catalog.tools, tool)
		catalog.candidates = append(catalog.candidates, toolfold.NewSOTACandidate(name, definitionSize(tool), string(hint.Requested), hint.Locked))
	}
	snapshot.SOTA = catalog
	startup, discovery := sotaState(ctx).limits()
	return snapshot.withSurface(sotaState(ctx).budget(), startup, discovery)
}

type sotaCatalogState struct {
	scene      toolfold.Scene
	tools      []map[string]any
	candidates []toolfold.SOTACandidate
	meta       []map[string]any
	reserved   int
}

// withSurface computes the session's static advertised surface from the catalog. Search never expands it: the list
// stays identical for the whole session after its first non-empty discovery (#41245), and every folded tool remains
// reachable through persona_tools_search and persona_tool_call with per-call authorization.
func (s toolSnapshot) withSurface(clientBytes int, startupBytes, discoveryBytes int) toolSnapshot {
	if s.SOTA == nil {
		return s
	}
	plan := toolfold.SelectSurfaceLimits(s.SOTA.scene, s.SOTA.candidates, clientBytes, s.SOTA.reserved, nil, startupBytes, discoveryBytes)
	s.Tools = []map[string]any{}
	var folded []toolfold.Entry
	core := make(map[string]bool)
	for _, tool := range s.SOTA.tools {
		name := tool["name"].(string)
		if plan.Eager(name) || directGuestReply(name) {
			meta := map[string]any{"anthropic/alwaysLoad": true}
			if plan.Reason(name) == toolfold.SOTAReasonPinned {
				meta[pinnedLoadingMeta] = true
			}
			s.Tools = append(s.Tools, map[string]any{"name": name, "description": tool["description"], "inputSchema": tool["inputSchema"], "_meta": meta})
			core[name] = true
			continue
		}
		folded = append(folded, toolfold.NewEntry(name, foldGroup(name), tool["description"].(string), tool["inputSchema"].(json.RawMessage)))
	}
	slices.SortFunc(s.Tools, func(a, b map[string]any) int {
		return strings.Compare(a["name"].(string), b["name"].(string))
	})
	if plan.HasMeta() {
		s.Tools = append(s.Tools, s.SOTA.meta...)
	}
	if s.CodeMode {
		s.Tools = append(s.Tools, codeExecToolDef())
		folded = append(folded, codeExecEntry())
	}
	s.Fold = newFoldState(folded, core)
	return s
}
