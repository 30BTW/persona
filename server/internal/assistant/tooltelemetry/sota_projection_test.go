package tooltelemetry

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
	"github.com/nwverse/persona/server/internal/toolschema"
)

func TestCompactUsageProjectsPinsAliasesAndReferenceBudgets(t *testing.T) {
	now := time.Now()
	tools := prompts.LocalizeWireTools(prompts.WireTools([]string{"ask_user", "task_plan", "agent_send"}, true), "en")
	tools = append(tools, proto.Tool{Name: "wide_tool", Description: strings.Repeat("a", 24_000)}, proto.Tool{Name: "secret_run"})
	visibility := &assistantwire.ToolVisibilityPolicies{Roles: map[assistantwire.ToolVisibilityRole]assistantwire.ToolVisibilityRule{
		assistantwire.ToolRoleMain: {Denylist: []string{"agent_send_advanced"}},
	}}
	base := NewCatalog(tools, nil, visibility, true, false, "exclude")
	catalog := base.WithMainSurface(nil, true, "", "en", nil)
	preferences := pins{}
	preferences.apply([]assistantwire.CapabilityPin{
		{Kind: assistantwire.CapabilityTool, Name: "task_dispatch", Scene: "main", Mode: assistantwire.CapabilityFolded},
		{Kind: assistantwire.CapabilityTool, Name: "task_plan", Scene: "main", Mode: assistantwire.CapabilityPinned},
		{Kind: assistantwire.CapabilityTool, Name: "ask_user", Scene: "main", Mode: assistantwire.CapabilityFolded},
		{Kind: assistantwire.CapabilityTool, Name: "wide_tool", Scene: "main", Mode: assistantwire.CapabilityPinned},
		{Kind: assistantwire.CapabilityTool, Name: "secret_run", Scene: "main", Mode: assistantwire.CapabilityPinned},
	})
	reply, scene, err := usageWindow("7d", "all", now)
	if err != nil {
		t.Fatal(err)
	}
	report := summarizeUsage(reply, scene, nil, catalog, preferences, nil, now)
	if report.BudgetProjection == nil || report.BudgetProjection.Source != assistantwire.CapabilityBudgetReference || report.RecommendedBudgetBytes != 20_000 || report.EagerContextBytes > 20_000 {
		t.Fatalf("reference projection is incomplete: %+v", report.BudgetProjection)
	}
	if profiles := report.BudgetProjection.Profiles; len(profiles) != 2 || profiles[0].DiscoveryBudgetBytes != 26_000 || profiles[1].DiscoveryBudgetBytes != 40_000 {
		t.Fatalf("reference profiles are incomplete: %+v", profiles)
	}
	entries := make(map[string]assistantwire.CapabilityUsageEntry)
	var eagerBytes int
	for _, tool := range toolschema.SOTAMetaDefinitions("en") {
		eagerBytes += weighted(tool)
	}
	for _, item := range report.Items {
		entries[item.Name] = item
		if item.EffectiveState == assistantwire.CapabilityStateEager {
			eagerBytes += item.SchemaBytes
		}
	}
	if eagerBytes != report.EagerContextBytes {
		t.Fatalf("report total %d does not match declarations and meta %d", report.EagerContextBytes, eagerBytes)
	}
	for _, tc := range []struct {
		name   string
		state  assistantwire.CapabilityLoadingState
		reason assistantwire.CapabilityLoadingReason
	}{
		{"ask_user", assistantwire.CapabilityStateEager, assistantwire.CapabilityLoadingRequired},
		{"task_dispatch", assistantwire.CapabilityStateFolded, assistantwire.CapabilityLoadingFolded},
		{"task_plan", assistantwire.CapabilityStateEager, assistantwire.CapabilityLoadingPinned},
		{"agent_send_advanced", assistantwire.CapabilityStateExcluded, assistantwire.CapabilityLoadingVisibility},
		{"wide_tool", assistantwire.CapabilityStateFolded, assistantwire.CapabilityLoadingBudget},
		{"secret_run", assistantwire.CapabilityStateFolded, assistantwire.CapabilityLoadingLocked},
	} {
		if row := entries[tc.name]; row.EffectiveState != tc.state || row.LoadingReason != tc.reason || row.SchemaBytes == 0 {
			t.Errorf("%s = %+v, want its typed declaration, %s/%s", tc.name, row, tc.state, tc.reason)
		}
	}
	if entries["task_dispatch"].DefaultState != assistantwire.CapabilityStateEager || entries["task_plan"].DefaultState != assistantwire.CapabilityStateFolded {
		t.Errorf("default state was influenced by manual preferences: %v", entries)
	}
	legacy := summarizeUsage(reply, scene, nil, base, nil, nil, now)
	encoded, err := json.Marshal(legacy)
	if err != nil || legacy.RecommendedBudgetBytes != toolfold.MainCoreBudget || strings.Contains(string(encoded), `"budget_projection"`) || strings.Contains(string(encoded), `"loading_reason"`) {
		t.Fatalf("legacy projection changed: %s (%v)", encoded, err)
	}
}

func TestCompactUsageUsesFreshOwnedSessionBudget(t *testing.T) {
	now := time.Now()
	tools := []proto.Tool{{Name: "ask_user"}, {Name: "task_plan"}}
	component := New("owner", func() Database { return nil }, t.Logf)
	client := &assistantwire.SOTAClientBudget{Client: assistantwire.CapabilityBudgetCodex, BudgetBytes: 3500}
	response := map[string]any{"tools": tools, "revision": "r1"}
	component.ApplyMainSurface(t.Context(), response, assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen}, "active", "en", client, nil)
	if response["sota_surface"] != true || response["folding"] != true {
		t.Fatalf("compact discovery was not enabled: %v", response)
	}
	base := NewCatalog(tools, nil, &assistantwire.ToolVisibilityPolicies{}, true, false, "exclude")
	for _, tc := range []struct {
		session string
		source  assistantwire.CapabilityBudgetSource
		budget  int
	}{
		{"active", assistantwire.CapabilityBudgetSession, 3500},
		{"other", assistantwire.CapabilityBudgetReference, 20_000},
		{"", assistantwire.CapabilityBudgetReference, 20_000},
	} {
		projection := base.WithMainSurface(component, true, tc.session, "en", nil).projectSOTAMain(nil, nil, now)
		if projection.budget.Source != tc.source || projection.state.BudgetBytes() != tc.budget {
			t.Errorf("%q source=%s budget=%d", tc.session, projection.budget.Source, projection.state.BudgetBytes())
		}
	}
	heartbeat := map[string]any{"unchanged": true, "revision": "r1"}
	client.Advertised = &assistantwire.SOTAClientAdvertisement{Session: "another", Revision: "r1", UsedBytes: 3200, PromotedCount: 1}
	component.ApplyMainSurface(t.Context(), heartbeat, assistantwire.ToolVisibilityDecision{}, "active", "en", client, nil)
	if component.budget.get("active", now).advertisement != nil {
		t.Fatal("an advertisement from another conversation was recorded")
	}
	client.Advertised.Session = "active"
	component.ApplyMainSurface(t.Context(), heartbeat, assistantwire.ToolVisibilityDecision{}, "active", "en", client, nil)
	profile := base.WithMainSurface(component, true, "active", "en", nil).projectSOTAMain(nil, nil, now).budget.Profiles[0]
	if ad := profile.LastAdvertised; ad == nil || ad.UsedBytes != 3200 || ad.RemainingBytes != 300 || ad.PromotedCount != 1 {
		t.Fatalf("valid confirmed advertised totals were not projected: %+v", profile)
	}
	rolled := base.WithMainSurface(component, true, "active", "en", func(string) bool { return false }).projectSOTAMain(nil, nil, now)
	if rolled.budget.Source != assistantwire.CapabilityBudgetSession || rolled.budget.Profiles[0].LastAdvertised != nil || rolled.state.BudgetBytes() != 3500 {
		t.Fatal("the new revision lost the recent client limit or reused its old advertisement")
	}
	component.ApplyMainSurface(t.Context(), map[string]any{"tools": tools, "revision": "r2"}, assistantwire.ToolVisibilityDecision{}, "active", "en", client, nil)
	if component.budget.get("active", now).advertisement != nil {
		t.Fatal("a stale list was reported against a changed catalog revision")
	}
	if stale := component.budget.get("active", now.Add(2*mainBudgetFreshness)); stale.session != "" {
		t.Fatal("a stale active observation escaped into the report")
	}
}

func TestCompactUsageUsesDiscoveredDemandAfterRequiredCapacity(t *testing.T) {
	now := time.Now()
	tools := prompts.LocalizeWireTools(prompts.WireTools([]string{"ask_user", "agent_send"}, true), "en")
	catalog := NewCatalog(tools, nil, &assistantwire.ToolVisibilityPolicies{}, true, false, "exclude").WithMainSurface(nil, true, "", "en", nil)
	rows := map[capabilityKey]dailyRow{
		{assistantwire.CapabilityTool, toolfold.AdvancedSendTool}: {CallsTotal: 6, CallsDirect: 1, CallsDiscovered: 5},
	}
	reply, scene, err := usageWindow("7d", "main", now)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range summarizeUsage(reply, scene, rows, catalog, nil, nil, now).Items {
		switch row.Name {
		case toolfold.AdvancedSendTool:
			if row.Recommendation != assistantwire.CapabilityRecommendPin || row.CallsFolded != 0 || row.CallsDiscovered != 5 {
				t.Fatal("the advanced alias recommendation did not count native discovery")
			}
		case "ask_user":
			if row.Recommendation != assistantwire.CapabilityRecommendNone {
				t.Fatal("the report recommended folding a required tool")
			}
		}
	}
	locked := func() func(string) toolfold.Sensitivity {
		return func(name string) toolfold.Sensitivity {
			if name == "agent_send" {
				return toolfold.SensitivityHigh
			}
			return toolfold.SensitivityNormal
		}
	}
	change := assistantwire.CapabilityPin{Kind: assistantwire.CapabilityTool, Name: toolfold.AdvancedSendTool, Mode: assistantwire.CapabilityPinned, Scene: "main"}
	if code, err := validateEagerTools([]assistantwire.CapabilityPin{change}, locked, func() Catalog { return catalog }); code != "sensitive_tool_locked" || err == nil {
		t.Fatal("the advanced alias passed the parent's sensitive lock")
	}
}

func TestCompactPinAliasesAreScopedToMain(t *testing.T) {
	tools := prompts.WireTools([]string{"task_plan"}, true)
	base := NewCatalog(tools, nil, &assistantwire.ToolVisibilityPolicies{}, true, false, "exclude")
	for _, tc := range []struct {
		name, scene      string
		compact, allowed bool
	}{
		{"main", "main", true, true},
		{"all", "*", true, true},
		{"ordinary", "ordinary", true, false},
		{"compact off", "main", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			change := assistantwire.CapabilityPin{Kind: assistantwire.CapabilityTool, Name: toolfold.DispatchTool, Mode: assistantwire.CapabilityPinned, Scene: tc.scene}
			catalog := func() Catalog { return base.WithMainSurface(nil, tc.compact, "", "en", nil) }
			code, err := validateEagerTools([]assistantwire.CapabilityPin{change}, func() func(string) toolfold.Sensitivity { return nil }, catalog)
			if tc.allowed && err != nil || !tc.allowed && (err == nil || code != "capability_tool_unknown") {
				t.Fatalf("allowed=%t, validation=(%s,%v)", tc.allowed, code, err)
			}
		})
	}
}
