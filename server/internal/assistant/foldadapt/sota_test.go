package foldadapt

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/toolfold"
	"github.com/nwverse/persona/server/internal/toolschema"
)

func TestMainSurfaceBudgetAndSchemas(t *testing.T) {
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		t.Run(lang, func(t *testing.T) {
			legacy := toolfold.Core(toolfold.SceneMain)
			names := append(slices.DeleteFunc(toolfold.SOTACore(), func(name string) bool { return name == toolfold.DispatchTool }), "task_plan", "schedule_routine")
			original := prompts.LocalizeWireTools(prompts.WireTools(names, true), lang)
			sota := MainSurface(original, lang)
			var baseline, meta int
			weights := make(map[string]int, len(sota))
			var candidates []toolfold.SOTACandidate
			legacy = append(legacy, "task_list", "task_get", "task_create", "task_update")
			legacyPlan := toolfold.Decide(toolfold.NewInput(toolfold.SceneMain, legacy, toolfold.WithFolding(true), toolfold.WithTaskKernel(true)))
			for _, name := range legacyPlan.EagerNames() {
				tool := prompts.Tool(name, lang)
				baseline += toolfold.WeightedDefinitionBytes(name, tool.Description, toolschema.Portable(tool.InputSchema))
			}
			for _, name := range []string{"persona_tools_search", "persona_tool_call"} {
				tool := prompts.Tool(name)
				baseline += toolfold.WeightedDefinitionBytes(name, tool.Description, toolschema.Portable(tool.InputSchema))
			}
			for _, tool := range toolschema.SOTAMetaDefinitions(lang) {
				meta += toolfold.WeightedDefinitionBytes(tool.Name, tool.Description, tool.InputSchema)
			}
			for _, tool := range sota {
				definition := toolschema.SOTADefinition(tool, lang)
				weight := toolfold.WeightedDefinitionBytes(tool.Name, definition.Description, definition.InputSchema)
				weights[tool.Name] = weight
				candidates = append(candidates, toolfold.NewSOTACandidate(tool.Name, weight, "", false))
				switch tool.Name {
				case "task_plan":
					if !tool.DeferLoading || !bytes.Equal(tool.InputSchema, prompts.RoleDispatchTool(tool.Name, lang).InputSchema) {
						t.Errorf("task_plan was eager or changed schema")
					}
				case toolfold.DispatchTool, "agent_send", "schedule_followup":
					var schema struct {
						Properties map[string]json.RawMessage
						Required   []string
					}
					wantFields := 6
					if tool.Name == toolfold.DispatchTool {
						wantFields = 10
					}
					if err := json.Unmarshal(tool.InputSchema, &schema); err != nil || len(schema.Properties) != wantFields || tool.DeferLoading {
						t.Errorf("%s: want %d direct properties, got %d, defer=%v (%v)", tool.Name, wantFields, len(schema.Properties), tool.DeferLoading, err)
					}
				case toolfold.AdvancedSendTool:
					if !tool.DeferLoading || !bytes.Equal(tool.InputSchema, prompts.Tool("agent_send", lang).InputSchema) {
						t.Errorf("agent_send_advanced was eager or changed schema")
					}
				case "schedule_routine":
					if !tool.DeferLoading || !bytes.Contains(tool.InputSchema, []byte(`"every"`)) {
						t.Errorf("schedule_routine was eager or missing the interval option")
					}
				}
			}
			selected := toolfold.SelectMainSurface(candidates, 26_000, meta, nil)
			for _, name := range toolfold.SOTACore() {
				if !selected.Eager(name) {
					t.Errorf("%s (%d B) was not direct", name, weights[name])
				}
			}
			t.Logf("legacy %d B; SOTA %d B (%d declarations)", baseline, selected.UsedBytes(), len(toolfold.SOTACore())+2)
			if selected.UsedBytes() > toolfold.MainSOTABudget {
				t.Fatalf("main surface exceeds %d B: %v", toolfold.MainSOTABudget, weights)
			}
		})
	}
}
