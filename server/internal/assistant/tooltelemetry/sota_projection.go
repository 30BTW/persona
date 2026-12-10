package tooltelemetry

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/foldadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
	"github.com/nwverse/persona/server/internal/toolschema"
)

type compactProjection struct {
	state, defaultState toolfold.SOTAPlan
	sizes               map[string]int
	definitions         map[string]proto.Tool
	visibility          assistantwire.ToolVisibilityDecision
	budget              assistantwire.CapabilityBudgetProjection
}

func weighted(tool proto.Tool) int {
	return toolfold.WeightedDefinitionBytes(tool.Name, tool.Description, tool.InputSchema)
}

func (c Catalog) projectSOTAMain(p pins, declared func(string) toolfold.Sensitivity, now time.Time) compactProjection {
	visibility := assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityFailClosed}
	if c.visibility != nil {
		visibility.Mode = assistantwire.ToolVisibilityOpen
		foldadapt.ApplyVisibilityRule(&visibility, c.visibility.Roles[assistantwire.ToolRoleMain], now)
	}
	client, source, language := assistantwire.SOTAClientBudget{}, assistantwire.CapabilityBudgetReference, c.language
	var permitted []proto.Tool
	if visibility.Mode != assistantwire.ToolVisibilityFailClosed {
		permitted = foldadapt.MainSurface(visibility.Filter(c.tools, compat.MCPToolIdentity), language, visibility.Denylist...)
		if c.mainBudget.session != "" {
			client, source = c.mainBudget.client, assistantwire.CapabilityBudgetSession
			if c.mainBudget.tools != nil {
				permitted, language = c.mainBudget.tools, c.mainBudget.language
			}
		}
	}
	metaBytes := 0
	if visibility.Mode != assistantwire.ToolVisibilityFailClosed {
		for _, tool := range toolschema.SOTAMetaDefinitions(language) {
			metaBytes += weighted(tool)
		}
	}
	sizes := make(map[string]int, len(c.tools))
	definitions := make(map[string]proto.Tool, len(c.tools))
	visible := make(map[string]bool, len(permitted))
	requested := make([]toolfold.SOTACandidate, 0, len(permitted))
	defaults := make([]toolfold.SOTACandidate, 0, len(permitted))
	for _, tool := range permitted {
		if visible[tool.Name] || !foldadapt.SOTAVisibilityAllows(visibility, tool.Name) {
			continue
		}
		visible[tool.Name] = true
		tool = toolschema.SOTADefinition(tool, language)
		size := weighted(tool)
		sizes[tool.Name], definitions[tool.Name] = size, tool
		mode := p.mode(capabilityKey{assistantwire.CapabilityTool, tool.Name}, toolfold.SceneMain)
		locked := toolfold.SOTASensitivityOf(tool.Name, declared) == toolfold.SensitivityHigh
		requested = append(requested, toolfold.NewSOTACandidate(tool.Name, size, string(mode), locked))
		defaults = append(defaults, toolfold.NewSOTACandidate(tool.Name, size, "", locked))
	}
	for _, tool := range foldadapt.MainSurface(c.tools, language) {
		if _, seen := sizes[tool.Name]; !seen {
			tool = toolschema.SOTADefinition(tool, language)
			sizes[tool.Name], definitions[tool.Name] = weighted(tool), tool
		}
	}
	state := toolfold.SelectMainSurface(requested, client.BudgetBytes, metaBytes, nil)
	defaultState := state
	if len(p) > 0 {
		defaultState = toolfold.SelectMainSurface(defaults, client.BudgetBytes, metaBytes, nil)
	}
	budget := assistantwire.CapabilityBudgetProjection{Source: source, Unit: assistantwire.CapabilityWeightedBytes}
	if source == assistantwire.CapabilityBudgetSession {
		profile := budgetProfile(client.Client, client.BudgetBytes, state)
		profile.LastAdvertised = c.mainBudget.advertisement
		budget.Profiles = []assistantwire.CapabilityBudgetProfile{profile}
	} else {
		budget.Profiles = []assistantwire.CapabilityBudgetProfile{
			budgetProfile(assistantwire.CapabilityBudgetAntigravity, 26_000, state),
			budgetProfile(assistantwire.CapabilityBudgetClaudeCode, 40_000, state),
		}
	}
	return compactProjection{state: state, defaultState: defaultState, sizes: sizes, definitions: definitions, visibility: visibility, budget: budget}
}

func budgetProfile(client assistantwire.CapabilityBudgetClient, discoveryBytes int, startup toolfold.SOTAPlan) assistantwire.CapabilityBudgetProfile {
	discoveryBytes = toolfold.SOTADiscoveryBudget(discoveryBytes)
	return assistantwire.CapabilityBudgetProfile{
		Client: client, StartupBudgetBytes: startup.BudgetBytes(), DiscoveryBudgetBytes: discoveryBytes,
		EagerContextBytes: startup.UsedBytes(), DiscoverySpareBytes: discoveryBytes - startup.UsedBytes(),
	}
}

func compactLoadingState(plan toolfold.SOTAPlan, name string) assistantwire.CapabilityLoadingState {
	if plan.Eager(name) {
		return assistantwire.CapabilityStateEager
	}
	if plan.Reason(name) != "" {
		return assistantwire.CapabilityStateFolded
	}
	return assistantwire.CapabilityStateExcluded
}

func (p compactProjection) describeTool(item assistantwire.CapabilityUsageEntry, declared func(string) toolfold.Sensitivity, windowCalls int64) assistantwire.CapabilityUsageEntry {
	item.EffectiveState, item.DefaultState = compactLoadingState(p.state, item.Name), compactLoadingState(p.defaultState, item.Name)
	item.SensitiveLocked = toolfold.SOTASensitivityOf(item.Name, declared) == toolfold.SensitivityHigh
	item.LoadingReason = assistantwire.CapabilityLoadingReason(p.state.Reason(item.Name))
	if item.EffectiveState == assistantwire.CapabilityStateExcluded && (item.SchemaBytes > 0 || item.Visibility == assistantwire.CapabilityVisibilityDisabled) {
		item.LoadingReason = assistantwire.CapabilityLoadingVisibility
	}
	if item.LoadingReason != assistantwire.CapabilityLoadingRequired {
		item.Recommendation = recommendSOTA(item, p.state.PinnableBytes(), windowCalls)
	}
	return item
}
