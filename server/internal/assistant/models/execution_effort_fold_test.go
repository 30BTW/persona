package models

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A gateway that serves a model only as its effort-suffixed ids ("m-low", "m-high", no "m") declares one model with
// those efforts, sent as the suffix: the picker shows it once, and its effort is not lost.
func TestChannelModelsFoldVariantsWithoutTheirBase(t *testing.T) {
	modelList := channelModels([]proto.ProviderModel{{ID: "g-low", Name: "G (low)", ContextWindow: 1 << 20}, {ID: "g-high"},
		{ID: "g-xhigh"}, {ID: "solo-high"}}, "")
	if len(modelList) != 2 {
		t.Fatalf("models = %+v", modelList)
	}
	g := modelList[0]
	if g.Canonical != "g" || g.Name != "G" || g.ContextWindow != 1<<20 || !slices.Equal(g.Efforts, []string{"low", "high", "xhigh"}) ||
		g.DefaultEffort != "high" || g.EffortWire == nil || g.EffortWire.Via != proto.EffortModelSuffix {
		t.Fatalf("folded = %+v", g)
	}
	if modelList[1].Canonical != "solo-high" {
		t.Fatalf("one level-like id alone is a model of its own: %+v", modelList[1])
	}
	d := ExecDecl{Runtimes: MergeRuntimeCaps(BuiltinRuntimeCaps(), nil), Channels: map[string]proto.ChannelSupply{},
		Machines: map[string]proto.MachineReadiness{}}
	d.Channels["gw"] = proto.ChannelSupply{Name: "gw", Kind: proto.ChannelManaged, Runtime: "claude",
		Endpoints: []proto.WireProtocol{proto.ProtocolAnthropicMessages}, Models: modelList}
	d.Aliases = []ExecAlias{{Name: "gw", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "gw"}}}
	v := d.Judge(proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "g", Effort: "xhigh"}, "")
	if v.Blocked() || v.WireModel != "g-xhigh" || v.WireEffort != "" || !v.Folded {
		t.Fatalf("judge = %+v", v)
	}
	// a session that ran the suffixed id reads back as the model at that effort
	if got := d.Judge(proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "g-high"}, "").Spec; got.Model != "g" || got.Effort != "high" {
		t.Fatalf("canonical = %+v", got)
	}
}

// channelModels must classify synthesized edges for suffixed models by model family vs protocol: cross-family models
// (e.g. Gemini served over Anthropic Messages for Claude Code) are bridged_experimental, while same-family models stay
// native; neither is blocked from running.
func TestChannelModelsCrossFamilyFoldedEdgeTier(t *testing.T) {
	modelList := channelModels([]proto.ProviderModel{
		{ID: "gemini-4-neon-high", ContextWindow: 1 << 20},
		{ID: "gemini-4-neon-xhigh", ContextWindow: 1 << 20},
		{ID: "claude-sonnet-5-5-low"},
		{ID: "claude-sonnet-5-5-high"},
	}, proto.ProtocolAnthropicMessages)
	if len(modelList) != 2 {
		t.Fatalf("models = %+v", modelList)
	}
	if modelList[0].Canonical != "gemini-4-neon" || len(modelList[0].Edges) != 1 || modelList[0].Edges[0].Tier != proto.EdgeBridgedExperimental {
		t.Fatalf("cross-family folded model = %+v, want bridged_experimental edge", modelList[0])
	}
	if modelList[1].Canonical != "claude-sonnet-5-5" || len(modelList[1].Edges) != 1 || modelList[1].Edges[0].Tier != proto.EdgeNative {
		t.Fatalf("same-family folded model = %+v, want native edge", modelList[1])
	}
	d := ExecDecl{Runtimes: MergeRuntimeCaps(BuiltinRuntimeCaps(), nil), Channels: map[string]proto.ChannelSupply{},
		Machines: map[string]proto.MachineReadiness{}}
	d.Channels["gw"] = proto.ChannelSupply{Name: "gw", Kind: proto.ChannelManaged, Runtime: "claude",
		Endpoints: []proto.WireProtocol{proto.ProtocolAnthropicMessages}, Models: modelList}
	d.Aliases = []ExecAlias{{Name: "gw", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "gw"}}}

	vGem := d.Judge(proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "gemini-4-neon", Effort: "high"}, "")
	if vGem.Blocked() || vGem.Level() != proto.CombinationNotice || vGem.Tier != proto.EdgeBridgedExperimental ||
		vGem.Recommended() || vGem.WireModel != "gemini-4-neon-high" || vGem.WireEffort != "" ||
		!slices.Contains(reasonCodes(vGem), proto.ReasonBridgedExperimental) {
		t.Fatalf("claude + gemini verdict = %+v", vGem)
	}
	vClaude := d.Judge(proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "claude-sonnet-5-5", Effort: "high"}, "")
	if vClaude.Blocked() || vClaude.Level() != proto.CombinationAllowed || vClaude.Tier != proto.EdgeNative || !vClaude.Recommended() {
		t.Fatalf("claude + claude verdict = %+v", vClaude)
	}
	// Same family on Gemini native stays native; cross-family Claude on OpenAI Responses is bridged_experimental.
	gemNative := channelModels([]proto.ProviderModel{{ID: "gemini-4-neon-high"}, {ID: "gemini-4-neon-xhigh"}}, proto.ProtocolGeminiNative)
	if gemNative[0].Edges[0].Tier != proto.EdgeNative {
		t.Fatalf("gemini on gemini_native = %+v", gemNative[0].Edges)
	}
	claudeOnResp := channelModels([]proto.ProviderModel{{ID: "claude-sonnet-5-5-low"}, {ID: "claude-sonnet-5-5-high"}}, proto.ProtocolOpenAIResponses)
	if claudeOnResp[0].Edges[0].Tier != proto.EdgeBridgedExperimental {
		t.Fatalf("claude on openai_responses = %+v", claudeOnResp[0].Edges)
	}
}

// The model list folds a declared model's effort ids into its one row (one row per model): the efforts beside it,
// each id still picking it (Aliases) and named by its effort (EffortModels).
func TestFoldEffortVariantsOneRowPerModel(t *testing.T) {
	declared := []proto.ProviderModel{{ID: "gemini-4-neon", Efforts: []string{"low", "high"}}, {ID: "gemini-4-neon-low", NoEffort: true},
		{ID: "gemini-4-neon-high", NoEffort: true}, {ID: "gemini-4-neon-xhigh", NoEffort: true}, {ID: "claude-opus-5-5"}}
	list := []proto.AgentModel{{ID: "default", Default: true}, {ID: "gemini-4-neon-low", Name: "gemini-4-neon-low"},
		{ID: "claude-opus-5-5", Name: "Opus 5.5"}, {ID: "gemini-4-neon", Name: "Gemini 4 Neon", Efforts: []string{"low", "high"}},
		{ID: "gemini-4-neon-high"}, {ID: "gemini-4-neon-xhigh"}}
	got := foldEffortVariants(list, declared)
	var ids []string
	for _, m := range got {
		ids = append(ids, m.ID)
	}
	if !slices.Equal(ids, []string{"default", "gemini-4-neon", "claude-opus-5-5"}) {
		t.Fatalf("rows = %v", ids)
	}
	g := got[1]
	if g.Name != "Gemini 4 Neon" || !slices.Equal(g.Efforts, []string{"low", "high", "xhigh"}) || g.DefaultEffort != "" ||
		g.EffortModels["xhigh"] != "gemini-4-neon-xhigh" || !slices.Contains(g.Aliases, "gemini-4-neon-low") || len(g.EffortModels) != 3 {
		t.Fatalf("folded row = %+v", g)
	}
	// only its variants listed: a row of its own, at high when none is picked
	only := foldEffortVariants([]proto.AgentModel{{ID: "x"}, {ID: "g-low"}, {ID: "g-xhigh", Name: "G XHigh"}},
		[]proto.ProviderModel{{ID: "g-low"}, {ID: "g-xhigh"}})
	if len(only) != 2 || only[1].ID != "g" || only[1].Name != "G" || only[1].DefaultEffort != "xhigh" ||
		!slices.Equal(only[1].Efforts, []string{"low", "xhigh"}) {
		t.Fatalf("variants only = %+v", only)
	}
	// nothing declared, or a lone level-like id: the list as it is
	if l := []proto.AgentModel{{ID: "a-high"}, {ID: "b"}}; !slices.EqualFunc(foldEffortVariants(l, []proto.ProviderModel{{ID: "a-high"}}), l,
		func(a, b proto.AgentModel) bool { return a.ID == b.ID }) {
		t.Fatal("a lone suffixed id was folded")
	}
}
