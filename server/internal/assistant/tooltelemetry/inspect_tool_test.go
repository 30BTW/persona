package tooltelemetry

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/foldadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestInspectToolUsesFullDefinitionAndUsagePolicy(t *testing.T) {
	tool := proto.Tool{
		Name:        "ask_user",
		Description: "Ask a question.\n" + strings.Repeat("Keep this whole paragraph. ", 12) + "\u65e5",
		InputSchema: json.RawMessage(`{
  "type": "object",
  "description": "Outer <rule>",
  "properties": {
    "note": {"type": ["string", "null"], "description": "\u65e5\nFilter", "anyOf": [{"description": "inner rule"}]},
    "flag": {"type": "boolean"},
    "free": true
  },
  "required": ["note"]
}`),
	}
	tools := []proto.Tool{tool}
	visibility := &assistantwire.ToolVisibilityPolicies{Roles: map[assistantwire.ToolVisibilityRole]assistantwire.ToolVisibilityRule{
		assistantwire.ToolRoleOrdinary: {Denylist: []string{tool.Name}},
	}}
	catalog := NewCatalog(tools, tools, visibility, true, false, "exclude", tools)
	p := pins{pinKey{capabilityKey{assistantwire.CapabilityTool, tool.Name}, "main"}: assistantwire.CapabilityFolded}
	for _, sceneName := range []string{"", "all", "main", "space", "leader", "ordinary"} {
		t.Run("scene="+sceneName, func(t *testing.T) {
			now := time.Now()
			window, scene, err := usageWindow("", sceneName, now)
			if err != nil {
				t.Fatal(err)
			}
			got, err := catalog.inspectTool(tool, scene, p, nil, now)
			if err != nil {
				t.Fatal(err)
			}
			usage := summarizeUsage(window, scene, nil, catalog, p, nil, now).Items[0]
			if got.Kind != assistantwire.CapabilityTool || got.Name != tool.Name || got.Source != "extension" ||
				got.LoadingScene != window.LoadingScene || got.DefaultState != usage.DefaultState || got.EffectiveState != usage.EffectiveState ||
				got.PinOverride != usage.PinOverride || got.SensitiveLocked != usage.SensitiveLocked {
				t.Fatalf("inspect loading policy = %+v, usage = %+v", got, usage)
			}
			compact, _ := json.Marshal(tool.InputSchema)
			descriptionBytes := len("Outer <rule>") + len("\u65e5\nFilter") + len("inner rule")
			want := assistantwire.CapabilityToolBytes{
				TotalBytes: foldadapt.Sizes(tools)[tool.Name], DescriptionBytes: len(tool.Description), SchemaBytes: len(compact),
				SchemaDescriptionBytes: descriptionBytes, SchemaStructureBytes: len(compact) - descriptionBytes,
			}
			if got.Breakdown != want || usage.SchemaBytes != want.TotalBytes {
				t.Fatalf("inspect bytes = %+v, usage = %d, want %+v", got.Breakdown, usage.SchemaBytes, want)
			}
			gotCompact, err := json.Marshal(json.RawMessage(got.InputSchema))
			if err != nil || string(gotCompact) != string(compact) || !strings.Contains(got.InputSchema, "\n  \"properties\"") || got.Description != tool.Description {
				t.Fatalf("inspect did not preserve the full definition: %s (%v)\n%q", got.InputSchema, err, got.Description)
			}
			props := got.Properties
			if len(props) != 3 || props[0].Name != "note" || props[0].Type != "string | null" || !props[0].Required ||
				props[0].Description != "\u65e5\nFilter" || props[1].Name != "flag" || props[1].Required || props[1].Type != "boolean" ||
				props[1].Bytes != len(`"flag":{"type":"boolean"}`) || props[2].Name != "free" ||
				props[0].Bytes <= props[1].Bytes || props[1].Bytes <= props[2].Bytes {
				t.Fatalf("inspect properties = %+v", props)
			}
		})
	}
}
