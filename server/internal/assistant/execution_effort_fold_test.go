//go:build !assistant_shard || assistant_task

package assistant

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A gateway that serves a model only as its effort-suffixed ids ("m-low", "m-high", no "m") declares one model with
// those efforts, sent as the suffix: the picker shows it once, and its effort is not lost.
func TestChannelModelsFoldVariantsWithoutTheirBase(t *testing.T) {
	models := channelModels([]proto.ProviderModel{{ID: "g-low", Name: "G (low)", ContextWindow: 1 << 20}, {ID: "g-high"},
		{ID: "g-xhigh"}, {ID: "solo-high"}}, "")
	if len(models) != 2 {
		t.Fatalf("models = %+v", models)
	}
	g := models[0]
	if g.Canonical != "g" || g.Name != "G" || g.ContextWindow != 1<<20 || !slices.Equal(g.Efforts, []string{"low", "high", "xhigh"}) ||
		g.DefaultEffort != "high" || g.EffortWire == nil || g.EffortWire.Via != proto.EffortModelSuffix {
		t.Fatalf("folded = %+v", g)
	}
	if models[1].Canonical != "solo-high" {
		t.Fatalf("one level-like id alone is a model of its own: %+v", models[1])
	}
	d := execDecl{runtimes: mergeRuntimeCaps(builtinRuntimeCaps(), nil), channels: map[string]proto.ChannelSupply{},
		machines: map[string]proto.MachineReadiness{}}
	d.channels["gw"] = proto.ChannelSupply{Name: "gw", Kind: proto.ChannelManaged, Runtime: "claude",
		Endpoints: []proto.WireProtocol{proto.ProtocolAnthropicMessages}, Models: models}
	d.aliases = []execAlias{{name: "gw", spec: proto.ExecutionSpec{Runtime: "claude", Channel: "gw"}}}
	v := d.judge(proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "g", Effort: "xhigh"}, "")
	if v.blocked() || v.wireModel != "g-xhigh" || v.wireEffort != "" || !v.folded {
		t.Fatalf("judge = %+v", v)
	}
	// a session that ran the suffixed id reads back as the model at that effort
	if got := d.judge(proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "g-high"}, "").spec; got.Model != "g" || got.Effort != "high" {
		t.Fatalf("canonical = %+v", got)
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

// channelModels must classify synthesized edges for suffixed models by model family vs protocol: cross-family models
// (e.g. Gemini served over Anthropic Messages for Claude Code) are bridged_experimental, while same-family models stay
// native; neither is blocked from running.
func TestChannelModelsCrossFamilyFoldedEdgeTier(t *testing.T) {
	models := channelModels([]proto.ProviderModel{
		{ID: "gemini-4-neon-high", ContextWindow: 1 << 20},
		{ID: "gemini-4-neon-xhigh", ContextWindow: 1 << 20},
		{ID: "claude-sonnet-5-5-low"},
		{ID: "claude-sonnet-5-5-high"},
	}, proto.ProtocolAnthropicMessages)
	if len(models) != 2 {
		t.Fatalf("models = %+v", models)
	}
	if models[0].Canonical != "gemini-4-neon" || len(models[0].Edges) != 1 || models[0].Edges[0].Tier != proto.EdgeBridgedExperimental {
		t.Fatalf("cross-family folded model = %+v, want bridged_experimental edge", models[0])
	}
	if models[1].Canonical != "claude-sonnet-5-5" || len(models[1].Edges) != 1 || models[1].Edges[0].Tier != proto.EdgeNative {
		t.Fatalf("same-family folded model = %+v, want native edge", models[1])
	}
	d := execDecl{runtimes: mergeRuntimeCaps(builtinRuntimeCaps(), nil), channels: map[string]proto.ChannelSupply{},
		machines: map[string]proto.MachineReadiness{}}
	d.channels["gw"] = proto.ChannelSupply{Name: "gw", Kind: proto.ChannelManaged, Runtime: "claude",
		Endpoints: []proto.WireProtocol{proto.ProtocolAnthropicMessages}, Models: models}
	d.aliases = []execAlias{{name: "gw", spec: proto.ExecutionSpec{Runtime: "claude", Channel: "gw"}}}

	vGem := d.judge(proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "gemini-4-neon", Effort: "high"}, "")
	if vGem.blocked() || vGem.level() != proto.CombinationNotice || vGem.tier != proto.EdgeBridgedExperimental ||
		vGem.recommended() || vGem.wireModel != "gemini-4-neon-high" || vGem.wireEffort != "" ||
		!slices.Contains(reasonCodes(vGem), proto.ReasonBridgedExperimental) {
		t.Fatalf("claude + gemini verdict = %+v", vGem)
	}
	vClaude := d.judge(proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "claude-sonnet-5-5", Effort: "high"}, "")
	if vClaude.blocked() || vClaude.level() != proto.CombinationAllowed || vClaude.tier != proto.EdgeNative || !vClaude.recommended() {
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

func TestReconcileFoldedEffortOnSessionRow(t *testing.T) {
	row := proto.Session{
		Model:     "gemini-4-neon-high",
		Effort:    "medium",
		ModelPick: &proto.ModelPick{Model: "gemini-4-neon", Effort: "high"},
	}
	reconcileFoldedEffort(&row)
	if row.Effort != "high" {
		t.Fatalf("reconciled effort = %q, want high", row.Effort)
	}
	// Before the next turn runs on the new folded model, keep the previous model's actual effort.
	pending := proto.Session{
		Model:     "claude-sonnet-5-5",
		Effort:    "medium",
		ModelPick: &proto.ModelPick{Model: "gemini-4-neon", Effort: "high"},
	}
	reconcileFoldedEffort(&pending)
	if pending.Effort != "medium" {
		t.Fatalf("pending turn effort = %q, want medium", pending.Effort)
	}
}
