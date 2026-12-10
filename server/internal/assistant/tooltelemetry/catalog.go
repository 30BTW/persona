package tooltelemetry

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/foldadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
)

// Catalog holds the Manager's current base tool definitions and scene loading settings for the owner report.
type Catalog struct {
	tools         []proto.Tool
	spaceTools    []proto.Tool
	extensions    map[string]bool
	visibility    *assistantwire.ToolVisibilityPolicies
	folding       bool
	loadAll       bool
	sensitiveMode string
	sotaMain      bool
	language      string
	mainBudget    mainBudgetObservation
}

// WithMainSurface gives the report its compact-main mode and any recent main
// client negotiation. Other scenes keep the existing projection.
func (c Catalog) WithMainSurface(component *Component, enabled bool, session, language string, currentRevision func(string) bool) Catalog {
	if enabled && !c.loadAll {
		c.sotaMain, c.language = true, language
		if component != nil {
			c.mainBudget = component.budget.get(session, time.Now())
			if c.mainBudget.session != "" && currentRevision != nil && !currentRevision(c.mainBudget.revision) {
				// Keep the recent client limit while waiting for its new list. The
				// prior revision's declarations and confirmed totals are stale.
				c.mainBudget.tools, c.mainBudget.advertisement = nil, nil
			}
		}
	}
	return c
}

func NewCatalog(tools, spaceTools []proto.Tool, visibility *assistantwire.ToolVisibilityPolicies, folding, loadAll bool, sensitiveMode string, extensionLists ...[]proto.Tool) Catalog {
	extensions := make(map[string]bool)
	for _, list := range extensionLists {
		for _, tool := range list {
			extensions[tool.Name] = true
		}
	}
	return Catalog{tools: tools, spaceTools: spaceTools, extensions: extensions, visibility: visibility,
		folding: folding, loadAll: loadAll, sensitiveMode: sensitiveMode}
}

func (c Catalog) hasTool(name string) bool {
	_, ok := c.tool(name)
	return ok
}

func (c Catalog) tool(name string) (proto.Tool, bool) {
	for _, tool := range slices.Backward(c.tools) {
		if tool.Name == name {
			return tool, true
		}
	}
	return proto.Tool{}, false
}

func (c Catalog) loadingReport(scene toolfold.Scene, p pins, declared func(string) toolfold.Sensitivity, now time.Time) (effective, defaults map[string]assistantwire.CapabilityLoadingState, visibility assistantwire.ToolVisibilityDecision) {
	effective, visibility = c.loadingStates(scene, p, declared, now)
	defaults = effective
	if len(p) > 0 {
		defaults, _ = c.loadingStates(scene, nil, declared, now)
	}
	return effective, defaults, visibility
}

func (c Catalog) loadingStates(scene toolfold.Scene, p pins, declared func(string) toolfold.Sensitivity, now time.Time) (map[string]assistantwire.CapabilityLoadingState, assistantwire.ToolVisibilityDecision) {
	if c.visibility == nil {
		return nil, assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityFailClosed}
	}
	tools := c.tools
	role := assistantwire.ToolVisibilityRole(scene.Name())
	if scene == toolfold.SceneSpace {
		tools, role = c.spaceTools, assistantwire.ToolRoleOrdinary
	}
	decision := assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen}
	foldadapt.ApplyVisibilityRule(&decision, c.visibility.Roles[role], now)
	tools = decision.Filter(tools, compat.MCPToolIdentity)
	if c.folding {
		tools = foldadapt.FilterBaseline(tools, scene, c.sensitiveMode, declared, decision.Allowlist)
	}
	plan := toolfold.Decide(toolfold.NewInput(scene, foldadapt.Names(tools),
		toolfold.WithFolding(c.folding), toolfold.WithLoadAll(c.loadAll), toolfold.WithDeferring(!c.loadAll),
		toolfold.WithLeader(scene == toolfold.SceneLeader), toolfold.WithTaskKernel(true),
		toolfold.WithSizes(foldadapt.Sizes(tools)), toolfold.WithSensitivity(declared), p.option(scene)))
	states := make(map[string]assistantwire.CapabilityLoadingState, len(tools))
	for i, tool := range tools {
		state := assistantwire.CapabilityStateEager
		if plan.DeferAt(i) {
			state = assistantwire.CapabilityStateFolded
		}
		states[tool.Name] = state
	}
	return states, decision
}
