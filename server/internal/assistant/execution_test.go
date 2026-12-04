//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// testDecl is a hub with one gateway channel served over Messages (native) and Responses (an experimental bridge for
// m-exp), run by Claude Code and Codex through two aliases, on m1 (in scope, everything ready) and m2 (out of scope).
func testDecl() execDecl {
	d := execDecl{runtimes: mergeRuntimeCaps(builtinRuntimeCaps(), nil), channels: map[string]proto.ChannelSupply{},
		machines: map[string]proto.MachineReadiness{}}
	d.channels["gw"] = proto.ChannelSupply{Name: "gw", Kind: proto.ChannelManaged,
		Endpoints: []proto.WireProtocol{proto.ProtocolAnthropicMessages, proto.ProtocolOpenAIResponses},
		Models: []proto.ChannelModel{
			{Canonical: "m1", Efforts: []string{"low", "high"}, Edges: []proto.ChannelEdge{
				{Protocol: proto.ProtocolAnthropicMessages, Tier: proto.EdgeNative},
				{Protocol: proto.ProtocolOpenAIResponses, Tier: proto.EdgeBridgedStable}}},
			{Canonical: "m-exp", Edges: []proto.ChannelEdge{
				{Protocol: proto.ProtocolAnthropicMessages, Tier: proto.EdgeNative},
				{Protocol: proto.ProtocolOpenAIResponses, Tier: proto.EdgeBridgedExperimental, Warnings: []string{"tool calls may be dropped"}}}},
		}}
	d.machines["m1"] = proto.MachineReadiness{Machine: "m1", Online: true, Known: true, Runtimes: []string{"claude", "codex"},
		Channels: []string{"gw"}}
	d.machines["m2"] = proto.MachineReadiness{Machine: "m2", Online: true, Known: true, Runtimes: []string{"claude"}}
	d.aliases = []execAlias{
		{name: "gw-claude", spec: proto.ExecutionSpec{Runtime: "claude", Channel: "gw"}},
		{name: "gw-codex", spec: proto.ExecutionSpec{Runtime: "codex", Channel: "gw"}},
	}
	d.channels = runnableRuntimes(d.channels, d.runtimes)
	return d
}

func reasonCodes(v execVerdict) []proto.CombinationReasonCode {
	var out []proto.CombinationReasonCode
	for _, r := range v.reasons {
		out = append(out, r.code)
	}
	return out
}

func TestExecutionSpecInheritsEmptyDimensions(t *testing.T) {
	top := proto.ExecutionSpec{Model: " m1 "}.Trimmed()
	got := top.Inherit(proto.ExecutionSpec{Runtime: "codex", Channel: "gw", Model: "m0", Effort: "high"})
	if want := (proto.ExecutionSpec{Runtime: "codex", Channel: "gw", Model: "m1", Effort: "high"}); got != want {
		t.Fatalf("inherit = %+v, want %+v", got, want)
	}
	if !(proto.ExecutionSpec{}).IsZero() || top.IsZero() {
		t.Fatal("IsZero")
	}
	if r, ok := proto.NativeChannelRuntime(proto.NativeChannel("agy")); !ok || r != "agy" {
		t.Fatalf("native channel round trip: %q %v", r, ok)
	}
	if l, ok := proto.ShellChannelLauncher(proto.ShellChannel("glm")); !ok || l != "glm" {
		t.Fatalf("shell channel round trip: %q %v", l, ok)
	}
	if _, ok := proto.NativeChannelRuntime("gw"); ok {
		t.Fatal("a managed channel read as native")
	}
}

// The three levels: native runs silently and is recommended, an experimental bridge runs with its notice and is never
// recommended, a combination with no common protocol is blocked with the reason and alternatives.
func TestValidateCombinationLevels(t *testing.T) {
	d := testDecl()
	native := d.judge(proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "m1"}, "m1")
	if native.level() != proto.CombinationAllowed || !native.recommended() || native.launcher != "gw-claude" || len(native.reasons) != 0 {
		t.Fatalf("native = %+v", native)
	}
	stable := d.judge(proto.ExecutionSpec{Runtime: "codex", Channel: "gw", Model: "m1"}, "m1")
	if stable.level() != proto.CombinationAllowed || stable.tier != proto.EdgeBridgedStable || stable.protocol != proto.ProtocolOpenAIResponses {
		t.Fatalf("stable bridge = %+v", stable)
	}
	exp := d.judge(proto.ExecutionSpec{Runtime: "codex", Channel: "gw", Model: "m-exp"}, "m1")
	if exp.level() != proto.CombinationNotice || exp.recommended() || exp.blocked() ||
		!slices.Contains(reasonCodes(exp), proto.ReasonBridgedExperimental) || !slices.Contains(reasonCodes(exp), proto.ReasonBridgeWarning) {
		t.Fatalf("experimental bridge = %+v", exp)
	}
	w := exp.wire(i18n.Lang("zh-Hans"))
	if w.Level != proto.CombinationNotice || len(w.Reasons) == 0 || !strings.Contains(w.Reasons[0].Text, "兼容桥接") {
		t.Fatalf("experimental bridge worded = %+v", w)
	}
	blocked := d.resolve(proto.ExecutionSpec{Runtime: "agy", Channel: "gw", Model: "m1"}, "m1")
	if !blocked.blocked() || reasonCodes(blocked)[0] != proto.ReasonNoCommonProtocol || len(blocked.alternatives) == 0 {
		t.Fatalf("blocked = %+v", blocked)
	}
	if blocked.err() == nil || blocked.wire(i18n.Lang("en")).Level != proto.CombinationBlocked {
		t.Fatalf("blocked err/wire = %v", blocked.err())
	}
	for _, alt := range blocked.alternatives {
		if alt.Model != "m1" || d.judge(alt, "m1").blocked() {
			t.Fatalf("alternative %+v does not run m1 on m1", alt)
		}
	}
	if v := d.judge(proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "nope"}, ""); reasonCodes(v)[0] != proto.ReasonModelNotOffered {
		t.Fatalf("unknown model = %+v", v)
	}
	if v := d.judge(proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "m1"}, "m2"); !slices.Contains(reasonCodes(v), proto.ReasonChannelOutOfScope) || !v.blocked() {
		t.Fatalf("out of scope = %+v", v)
	}
	if v := d.judge(proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "m1"}, "m9"); !slices.Contains(reasonCodes(v), proto.ReasonMachineUnknown) {
		t.Fatalf("unknown machine = %+v", v)
	}
}

// An empty runtime or channel is filled as the hub would run it: the best runnable alias.
func TestResolveFillsEmptyDimensions(t *testing.T) {
	d := testDecl()
	v := d.resolve(proto.ExecutionSpec{Channel: "gw", Model: "m-exp"}, "m1")
	if v.blocked() || v.spec.Runtime != "claude" || v.launcher != "gw-claude" || !v.recommended() {
		t.Fatalf("resolve = %+v, want the native claude alias over the experimental codex one", v)
	}
	v = d.resolve(proto.ExecutionSpec{Runtime: "codex", Model: "m1"}, "m1")
	if v.blocked() || v.spec.Channel != "gw" || v.launcher != "gw-codex" {
		t.Fatalf("resolve runtime only = %+v", v)
	}
}

func TestEffortClampedAndSuffixFolded(t *testing.T) {
	d := testDecl()
	v := d.judge(proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "m1", Effort: "max"}, "")
	if v.level() != proto.CombinationNotice || v.wireEffort != "high" || !slices.Contains(reasonCodes(v), proto.ReasonEffortClamped) {
		t.Fatalf("clamp = %+v", v)
	}
	if got := clampEffort("medium", []string{"high", "max"}); got != "high" {
		t.Fatalf("clamp below the weakest = %q", got)
	}
	models := channelModels([]proto.ProviderModel{{ID: "m"}, {ID: "m-high"}, {ID: "m-low"}, {ID: "solo-high"}}, proto.ProtocolOpenAIChat)
	if len(models) != 2 || models[0].Canonical != "m" || !slices.Equal(models[0].Efforts, []string{"low", "high"}) ||
		len(models[0].Edges) != 1 || models[0].Edges[0].EffortVia != proto.EffortModelSuffix {
		t.Fatalf("folded = %+v", models)
	}
	if models[1].Canonical != "solo-high" {
		t.Fatalf("an id whose base is not listed is a model of its own: %+v", models[1])
	}
	ch := proto.ChannelSupply{Name: "s", Kind: proto.ChannelManaged, Runtime: "pi",
		Endpoints: []proto.WireProtocol{proto.ProtocolOpenAIChat}, Models: models}
	d.channels["s"] = ch
	d.runtimes["pi"] = proto.RuntimeCapability{Runtime: "pi", Protocols: []proto.WireProtocol{proto.ProtocolOpenAIChat}}
	d.aliases = append(d.aliases, execAlias{name: "s-pi", spec: proto.ExecutionSpec{Runtime: "pi", Channel: "s"}})
	v = d.judge(proto.ExecutionSpec{Runtime: "pi", Channel: "s", Model: "m-high"}, "")
	if v.blocked() || v.spec.Model != "m" || v.spec.Effort != "high" || v.wireModel != "m-high" {
		t.Fatalf("suffix model = %+v", v)
	}
}

// A Claude model no one gave thinking levels (a gateway's list, a launcher set up only through its env, whose alias
// names the model) is offered at every level the catalog knows for it, in any spelling, rather than once at its
// default: the model panel offered Opus 5.5 at "Automatic" alone. A model the catalog does not know, one that takes no
// level, a launcher that names no model and a runtime that takes no level are judged once, as before.
func TestVerdictsOfferTheCatalogsLevelsForAModelWithoutItsOwn(t *testing.T) {
	d := execDecl{runtimes: mergeRuntimeCaps(builtinRuntimeCaps(), nil), channels: map[string]proto.ChannelSupply{},
		machines: map[string]proto.MachineReadiness{}}
	messages := []proto.WireProtocol{proto.ProtocolAnthropicMessages}
	d.channels["gw"] = proto.ChannelSupply{Name: "gw", Kind: proto.ChannelManaged, Runtime: "claude", Endpoints: messages,
		Models: []proto.ChannelModel{
			{Canonical: "claude-opus-5-5[1m]", Name: "Opus 5.5"},
			{Canonical: "vendor/claude-opus-5-5-20261101"},
			{Canonical: "relay-large", DefaultEffort: "high"},
			{Canonical: "claude-opus-5", EffortWire: &proto.EffortWire{Via: proto.EffortNone}},
		}}
	d.channels["omp-gw"] = proto.ChannelSupply{Name: "omp-gw", Kind: proto.ChannelManaged, Runtime: "omp", Endpoints: messages,
		Models: []proto.ChannelModel{{Canonical: "claude-opus-5-5"}}}
	for _, name := range []string{"shell:work", "shell:plain"} {
		d.channels[name] = proto.ChannelSupply{Name: name, Kind: proto.ChannelExternalShell, Runtime: "claude"}
	}
	d.machines["m1"] = proto.MachineReadiness{Machine: "m1", Online: true, Known: true, Runtimes: []string{"claude", "omp"},
		Channels: []string{"gw", "omp-gw", "shell:work", "shell:plain"}}
	d.aliases = []execAlias{
		{name: "work", spec: proto.ExecutionSpec{Runtime: "claude", Channel: "shell:work", Model: "claude-opus-5-5[1m]"}},
		{name: "plain", spec: proto.ExecutionSpec{Runtime: "claude", Channel: "shell:plain"}},
	}
	d.channels = runnableRuntimes(d.channels, d.runtimes)

	got := map[string][]string{}
	for _, v := range d.verdicts("m1", i18n.Lang("en")) {
		if !v.Recommended {
			t.Fatalf("not recommended: %+v", v)
		}
		key := v.Spec.Channel + " " + v.Spec.Model
		got[key] = append(got[key], v.Spec.Effort)
	}
	all := []string{"low", "medium", "high", "xhigh", "max"}
	for key, want := range map[string][]string{
		"gw claude-opus-5-5[1m]":             all,
		"gw vendor/claude-opus-5-5-20261101": all,
		"shell:work claude-opus-5-5[1m]":     all,
		"gw relay-large":                     {"high"},
		"gw claude-opus-5":                   {""},
		"omp-gw claude-opus-5-5":             {""},
		"shell:plain ":                       {""},
	} {
		if !slices.Equal(got[key], want) {
			t.Errorf("%s: efforts %q, want %q", key, got[key], want)
		}
	}
}

// A managed provider model saved with NoEffort: true carries EffortWire{Via: EffortNone} into ChannelModel so verdicts
// judge it once without catalog effort backfill and explicit effort requests warn as ignored. The reverse projection
// (storedChannel.providerModels) preserves EffortNone as ProviderModel.NoEffort.
func TestChannelModelsAndVerdictsHonorNoEffort(t *testing.T) {
	models := channelModels([]proto.ProviderModel{
		{ID: "claude-opus-5-5", NoEffort: true},
		{ID: "claude-sonnet-5", NoEffort: true, Efforts: []string{"low"}, DefaultEffort: "low"},
		{ID: "claude-opus-5"},
	}, proto.ProtocolAnthropicMessages)
	if len(models) != 3 {
		t.Fatalf("models = %+v", models)
	}
	for _, idx := range []int{0, 1} {
		m := models[idx]
		if m.EffortWire == nil || m.EffortWire.Via != proto.EffortNone || len(m.Efforts) != 0 || m.DefaultEffort != "" {
			t.Errorf("channelModels[%d] (%s) = %+v, want EffortWire{Via: none} and empty efforts", idx, m.Canonical, m)
		}
	}
	if m := models[2]; m.EffortWire != nil || len(m.Efforts) != 0 {
		t.Errorf("channelModels[2] (%s) = %+v, want unknown efforts (nil EffortWire)", m.Canonical, m)
	}

	d := execDecl{runtimes: mergeRuntimeCaps(builtinRuntimeCaps(), nil), channels: map[string]proto.ChannelSupply{},
		machines: map[string]proto.MachineReadiness{}}
	d.channels["gw"] = proto.ChannelSupply{Name: "gw", Kind: proto.ChannelManaged, Runtime: "claude",
		Endpoints: []proto.WireProtocol{proto.ProtocolAnthropicMessages}, Models: models}
	d.machines["m1"] = proto.MachineReadiness{Machine: "m1", Online: true, Known: true, Runtimes: []string{"claude"},
		Channels: []string{"gw"}}
	d.channels = runnableRuntimes(d.channels, d.runtimes)

	got := map[string][]string{}
	for _, v := range d.verdicts("m1", i18n.Lang("en")) {
		key := v.Spec.Channel + " " + v.Spec.Model
		got[key] = append(got[key], v.Spec.Effort)
	}
	all := []string{"low", "medium", "high", "xhigh", "max"}
	for key, want := range map[string][]string{
		"gw claude-opus-5-5": {""},
		"gw claude-sonnet-5": {""},
		"gw claude-opus-5":   all,
	} {
		if !slices.Equal(got[key], want) {
			t.Errorf("%s: verdicts efforts %q, want %q", key, got[key], want)
		}
	}
	if v := d.judge(proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "claude-opus-5-5", Effort: "high"}, "m1"); v.wireEffort != "" || !slices.Contains(reasonCodes(v), proto.ReasonEffortIgnored) {
		t.Errorf("judge explicit effort on NoEffort model = %+v, want ReasonEffortIgnored and empty wireEffort", v)
	}

	ch := storedChannel{
		Name: "ch",
		Models: []proto.ChannelModel{
			{Canonical: "claude-opus-5-5", EffortWire: &proto.EffortWire{Via: proto.EffortNone}},
			{Canonical: "claude-opus-5"},
		},
	}
	pms := ch.providerModels()
	if len(pms) != 2 || !pms[0].NoEffort || len(pms[0].Efforts) != 0 || pms[1].NoEffort {
		t.Errorf("storedChannel.providerModels() = %+v, want [0].NoEffort=true and [1].NoEffort=false", pms)
	}
}

// One channel, one key, one scope: two runtimes run it through two launcher aliases, which every launcher reader
// sees and launchers.managed never keeps; they are edited only through the channel.
func TestSharedChannelAliases(t *testing.T) {
	s, mux := launcherTestService(t)
	ctx := context.Background()
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/channels/gw", testChannel); code != 200 {
		t.Fatal(code, raw)
	}
	list := s.storedLaunchers(ctx)
	if len(list) != 3 || list[2].Name != "gw-omp" || list[2].Agent != "omp" {
		t.Fatalf("aliases = %+v, want the two named ones and omp, which speaks Messages too", list)
	}
	for _, l := range list {
		if l.channelAlias != "gw" || l.Channel != "gw" || l.KeySealed == "" || l.KeySealed != list[0].KeySealed || l.BaseURL != "https://gw.example.com" {
			t.Fatalf("alias %s = %+v", l.Name, l)
		}
	}
	if list[1].Agent != "codex" || list[1].Model != "m1" || list[0].Agent != "" {
		t.Fatalf("bindings = %+v", list)
	}
	var raw []json.RawMessage
	if _, err := s.store().Setting(ctx, launchersManagedKey, &raw); err != nil || len(raw) != 0 {
		t.Fatalf("launchers.managed keeps the aliases: %d %v", len(raw), err)
	}
	if code, body := launcherCall(t, mux, "GET", "/api/v1/launchers", ""); code != 200 || !strings.Contains(body, `"gw-codex"`) || strings.Contains(body, fakeKey) {
		t.Fatalf("launcher list = %d %s", code, body)
	}
	if code, body := launcherCall(t, mux, "PUT", "/api/v1/launchers/gw-claude", `{"base_url":"https://x.example.com","model":"m1"}`); code != 400 {
		t.Fatalf("alias edit = %d %s", code, body)
	}
	if code, body := launcherCall(t, mux, "DELETE", "/api/v1/launchers/gw-codex", ""); code != 400 {
		t.Fatalf("alias delete = %d %s", code, body)
	}
	code, body := launcherCall(t, mux, "GET", "/api/v1/execution/channels", "")
	if code != 200 || strings.Contains(body, fakeKey) || strings.Contains(body, "key_sealed") || !strings.Contains(body, `"has_key":true`) {
		t.Fatalf("channel view = %d %s", code, body)
	}
	// A channel no runtime speaks runs nothing and is refused.
	if code, body := launcherCall(t, mux, "PUT", "/api/v1/execution/channels/acp", `{"base_url":"https://acp.example.com","endpoints":["acp_native"]}`); code != 400 {
		t.Fatalf("a channel nothing runs on = %d %s", code, body)
	}
	// Saved again without bindings (a newer client), the names stay.
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/channels/gw", `{"base_url":"https://gw.example.com","endpoints":[{"protocol":"anthropic_messages"},{"protocol":"openai_responses"}],"models":[{"canonical":"m1","efforts":["low","high"]}]}`); code != 200 {
		t.Fatal(code, raw)
	}
	if l, ok := s.managedNamed(ctx, "gw-codex"); !ok || l.Model != "m1" {
		t.Fatalf("gw-codex after a save without bindings = %+v %v", l, ok)
	}
	if code, body := launcherCall(t, mux, "GET", "/api/v1/execution/catalog", ""); code != 200 || !strings.Contains(body, `"launcher":"gw-codex"`) {
		t.Fatalf("catalog = %d %s", code, body)
	}
	code, body = launcherCall(t, mux, "POST", "/api/v1/execution/validate", `{"spec":{"runtime":"codex","channel":"gw","model":"m1"}}`)
	if code != 200 || strings.Contains(body, `"launcher"`) || !strings.Contains(body, `"level":"allowed"`) {
		t.Fatalf("validate = %d %s", code, body)
	}
}

// Every change is a rollback point; a rollback restores it (the launchers a change folded in included) and is a point
// itself, so it can be undone.
func TestChannelLedgerRollback(t *testing.T) {
	s, mux := launcherTestService(t)
	ctx := context.Background()
	if code, raw := launcherCall(t, mux, "POST", "/api/v1/launchers", `{"name":"gw-claude","base_url":"https://old.example.com","model":"m1","api_key":"`+fakeKey+`"}`); code != 200 {
		t.Fatal(code, raw)
	}
	folded := strings.Replace(testChannel, `"bindings"`, `"replace_launchers":["gw-claude"],"bindings"`, 1)
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/channels/gw", folded); code != 200 {
		t.Fatal(code, raw)
	}
	if l, _ := s.managedNamed(ctx, "gw-claude"); l.channelAlias != "gw" {
		t.Fatalf("gw-claude not folded into the channel: %+v", l)
	}
	moved := strings.Replace(testChannel, "https://gw.example.com", "https://new.example.com", 1)
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/channels/gw?x=1", strings.Replace(moved, `{"base_url"`, `{"revision":2,"base_url"`, 1)); code != 409 {
		t.Fatalf("a stale revision = %d %s", code, raw)
	}
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/channels/gw", strings.Replace(moved, `{"base_url"`, `{"revision":1,"base_url"`, 1)); code != 200 {
		t.Fatal(code, raw)
	}
	if l, _ := s.managedNamed(ctx, "gw-codex"); l.BaseURL != "https://new.example.com" {
		t.Fatalf("after the move: %+v", l)
	}
	if code, raw := launcherCall(t, mux, "POST", "/api/v1/execution/channels/rollback", ""); code != 200 {
		t.Fatal(code, raw)
	}
	if l, _ := s.managedNamed(ctx, "gw-codex"); l.BaseURL != "https://gw.example.com" {
		t.Fatalf("rolled back: %+v", l)
	}
	v, err := s.channelCatalogView(ctx)
	if err != nil || v.Revision != 3 || len(v.Rollbacks) != 2 || v.Rollbacks[0].Action != "rollback" {
		t.Fatalf("ledger = %+v %v", v, err)
	}
	// Back to before the channel: gw-claude is the launcher of its own again, its key kept.
	if code, raw := launcherCall(t, mux, "POST", "/api/v1/execution/channels/rollback", `{}`); code != 200 {
		t.Fatal(code, raw)
	}
	if code, raw := launcherCall(t, mux, "POST", "/api/v1/execution/channels/rollback", `{"revision":`+jsonInt(v.Rollbacks[1].Revision)+`}`); code != 200 {
		t.Fatal(code, raw)
	}
	l, ok := s.managedNamed(ctx, "gw-claude")
	if !ok || l.channelAlias != "" || l.BaseURL != "https://old.example.com" || l.KeySealed == "" {
		t.Fatalf("gw-claude restored = %+v %v", l, ok)
	}
	if _, ok := s.managedNamed(ctx, "gw-codex"); ok {
		t.Fatal("the channel's alias outlived the channel")
	}
	if code, raw := launcherCall(t, mux, "DELETE", "/api/v1/execution/channels/nope", ""); code != 404 {
		t.Fatalf("delete unknown = %d %s", code, raw)
	}
}

// A channel's own quota source is its aliases' usage pool; an admission group's quota_pool still wins.
func TestChannelQuotaHeadroom(t *testing.T) {
	s, d := routingRig(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 27, 7, 0, 0, 0, time.UTC)
	in := proto.ChannelConfig{Name: "gw", BaseURL: "https://gw.example.com", Endpoints: []proto.ChannelEndpoint{{Protocol: proto.ProtocolOpenAIResponses}},
		Quota:          &proto.ChannelQuota{Source: "pool-a", Provider: "codex"},
		Models:         []proto.ChannelModel{{Canonical: "gpt-x", QuotaPool: "gpt"}},
		LegacyBindings: []proto.LegacyChannelBinding{{Runtime: "codex", Alias: "gw-codex"}}}
	if err := s.saveChannel(ctx, in, nil); err != nil {
		t.Fatal(err)
	}
	a := proto.UsageAccount{ID: "a", Provider: "codex", Ref: "pool-a:1", SampledAt: now,
		Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 10, "gpt")}}
	b := proto.UsageAccount{ID: "b", Provider: "codex", Ref: "pool-b:1", SampledAt: now,
		Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 0, "")}}
	d.accounts = []proto.UsageAccount{a, b}
	got := s.candidateHeadroomAt(ctx, d.accounts, "m1", "gw-codex", "gpt-x", now)
	if !got.Known || got.Accounts != 1 || math.Abs(got.H-0.07) > 1e-9 {
		t.Fatalf("channel pool headroom = %+v, want pool-a's 7 points", got)
	}
	withLauncherGroups(s, LauncherGroup{Name: "g", Launchers: []string{"gw-codex"}, Cap: 2,
		QuotaPool: &GatewayQuotaPool{Source: "pool-b", Provider: "codex"}})
	got = s.candidateHeadroomAt(ctx, d.accounts, "m1", "gw-codex", "gpt-x", now)
	if !got.Known || got.Accounts != 1 || math.Abs(got.H-0.17) > 1e-9 {
		t.Fatalf("the group's pool must win: %+v", got)
	}
}

// A tier candidate or a pick given as runtime + channel runs on the alias; one that keeps them follows a rebinding.
func TestFourDimensionsProjectOntoLaunchers(t *testing.T) {
	s, mux := launcherTestService(t)
	ctx := context.Background()
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/channels/gw", testChannel); code != 200 {
		t.Fatal(code, raw)
	}
	tiers := map[string]ModelTier{"dev": {Runtime: "codex", Channel: "gw", Model: "m1"},
		"old": {Launcher: "gw-claude", Model: "m1"}}
	if err := s.projectTiers(ctx, tiers); err != nil {
		t.Fatal(err)
	}
	if tiers["dev"].Launcher != "gw-codex" || tiers["old"].Runtime != "" || tiers["old"].Launcher != "gw-claude" {
		t.Fatalf("projected = %+v", tiers)
	}
	if err := s.projectTiers(ctx, map[string]ModelTier{"x": {Runtime: "agy", Channel: "gw"}}); err == nil {
		t.Fatal("agy on gw projected")
	}
	list := s.reprojectCandidates(ctx, []TierCandidate{{Launcher: "renamed", Runtime: "codex", Channel: "gw"}, {Launcher: "plain"}})
	if list[0].Launcher != "gw-codex" || list[1].Launcher != "plain" {
		t.Fatalf("reprojected = %+v", list)
	}
	p := modelPick{Launcher: "gw-codex", Runtime: "codex", Channel: "gw"}
	if w := p.wire(); w.Runtime != "codex" || w.Channel != "gw" || w.Launcher != "gw-codex" {
		t.Fatalf("pick wire = %+v", w)
	}
	// The spec is the identity: given with a launcher, the dimensions win and the launcher is their alias.
	in, err := s.projectPick(ctx, "sid", "", proto.ModelPick{Launcher: "gw-claude", Runtime: "codex", Channel: "gw"})
	if err != nil || in.Runtime != "codex" || in.Channel != "gw" || in.Launcher != "gw-codex" {
		t.Fatalf("the dimensions win over a launcher given: %+v %v", in, err)
	}
	// A launcher alone (an older client) is read as the spec it stands for.
	if in, err = s.projectPick(ctx, "sid", "", proto.ModelPick{Launcher: "gw-claude", Model: "m1"}); err != nil ||
		in.Runtime != "claude" || in.Channel != "gw" || in.Model != "m1" {
		t.Fatalf("a launcher alone = %+v %v", in, err)
	}
	if _, err = s.projectPick(ctx, "sid", "", proto.ModelPick{Launcher: "gw-claude", Channel: "other"}); err == nil {
		t.Fatal("an unknown channel was picked through a launcher")
	}
}

// A spec keeps its canonical model in every record; the upstream's id (an effort carried as its suffix) and the alias
// are made only where a turn goes out to a computer, beside the spec as "exec".
func TestSpecGoesOutAsExecTurn(t *testing.T) {
	d := execDecl{runtimes: mergeRuntimeCaps(builtinRuntimeCaps(), nil), channels: map[string]proto.ChannelSupply{},
		machines: map[string]proto.MachineReadiness{}}
	d.channels["ag"] = proto.ChannelSupply{Name: "ag", Kind: proto.ChannelManaged,
		Endpoints:   []proto.WireProtocol{proto.ProtocolAnthropicMessages},
		ModelPolicy: &proto.ModelPolicy{Mode: proto.ModelPolicyPassthrough},
		Models: []proto.ChannelModel{{Canonical: "gemini-4-neon", Efforts: []string{"high", "xhigh"},
			EffortWire: &proto.EffortWire{Via: proto.EffortModelSuffix}}}}
	d.channels = runnableRuntimes(d.channels, d.runtimes)
	d.aliases = []execAlias{{name: "ag", spec: proto.ExecutionSpec{Runtime: "claude", Channel: "ag"}}}
	p, err := d.projectSpec("", proto.ExecutionSpec{Runtime: "claude", Channel: "ag", Model: "gemini-4-neon-xhigh"}, "")
	if err != nil || p.spec.Model != "gemini-4-neon" || p.spec.Effort != "xhigh" || p.launcher != "ag" {
		t.Fatalf("projected = %+v %v", p, err)
	}
	out, ok := d.execTurnOf(p.spec)
	if !ok || out.launcher != "ag" || !out.folded || out.turn.WireModel != "gemini-4-neon-xhigh" || out.turn.WireEffort != "" ||
		out.turn.Spec != (proto.ExecutionSpec{Runtime: "claude", Channel: "ag", Model: "gemini-4-neon", Effort: "xhigh"}) {
		t.Fatalf("exec turn = %+v %v", out, ok)
	}
	if _, err := d.projectSpec("", proto.ExecutionSpec{Runtime: "codex", Channel: "ag"}, ""); err == nil {
		t.Fatal("codex has no protocol on ag, yet projected")
	}
	if _, ok := d.execTurnOf(proto.ExecutionSpec{Model: "m"}); ok {
		t.Fatal("a pick without a spec went out as one")
	}
	// No alias runs the pair: nothing to start it with on a computer.
	d.aliases = nil
	if _, err := d.projectSpec("", proto.ExecutionSpec{Runtime: "claude", Channel: "ag"}, ""); err == nil {
		t.Fatal("a pair no alias runs was projected")
	}
}

func TestLastGoodKeptAndRestorable(t *testing.T) {
	s, mux := launcherTestService(t)
	ctx := context.Background()
	if code, body := launcherCall(t, mux, "GET", "/api/v1/assistant/conversations/sid-1/model/last-good", ""); code != 200 || !strings.Contains(body, `"last_good":null`) {
		t.Fatalf("none kept = %d %s", code, body)
	}
	if code, body := launcherCall(t, mux, "POST", "/api/v1/assistant/conversations/sid-1/model/restore", ""); code != 404 {
		t.Fatalf("restore with none = %d %s", code, body)
	}
	at := time.Date(2026, 11, 27, 8, 0, 0, 0, time.UTC)
	g := proto.LastGoodSpec{Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "m1"}, Machine: "server", At: at}
	s.keepLastGood(ctx, "sid-1", g)
	var stored map[string]proto.LastGoodSpec
	if _, err := s.store().Setting(ctx, lastGoodKey, &stored); err != nil || stored["sid-1"].Spec.Channel != "gw" {
		t.Fatalf("stored = %+v %v", stored, err)
	}
	// The same execution a minute later is not written again.
	later := g
	later.At = at.Add(time.Minute)
	s.keepLastGood(ctx, "sid-1", later)
	if got, _ := s.lastGoodOf(ctx, "sid-1"); !got.At.Equal(at) {
		t.Fatalf("rewritten for the same execution: %+v", got)
	}
	code, body := launcherCall(t, mux, "GET", "/api/v1/assistant/conversations/sid-1/model/last-good", "")
	if code != 200 || !strings.Contains(body, `"channel":"gw"`) || strings.Contains(body, `"launcher"`) {
		t.Fatalf("kept = %d %s", code, body)
	}
	// Restoring goes through every check of a pick: sid-1 is no assistant conversation here, so nothing is picked.
	if code, body := launcherCall(t, mux, "POST", "/api/v1/assistant/conversations/sid-1/model/restore", ""); code == 200 || code >= 500 {
		t.Fatalf("restore on no assistant conversation = %d %s", code, body)
	}
}

// The channels' sealed fields, and those of the ledger that keeps their earlier versions, are re-sealed by the key
// rotation.
func TestTheChannelsSealedFieldsAreReSealed(t *testing.T) {
	for key, typ := range map[string]reflect.Type{execChannelsKey: reflect.TypeOf(storedChannel{}),
		execChannelLedgerKey: reflect.TypeOf(ledgerChannel{}), execChannelLedgerLaunchersKey: reflect.TypeOf(ledgerLauncher{})} {
		i := slices.IndexFunc(db.SealedSettings(), func(s db.SealedSetting) bool { return s.Key == key })
		if i < 0 || !db.SealedSettings()[i].List {
			t.Fatalf("%s is not a list in db.SealedSettings", key)
		}
		sealed := sealedJSONFields(typ)
		if len(sealed) == 0 {
			t.Fatalf("no sealed field found in %s", typ)
		}
		for _, name := range sealed {
			if !slices.Contains(db.SealedSettings()[i].Fields, name) {
				t.Errorf("%s's %s is sealed and not re-sealed by the key rotation", typ, name)
			}
		}
	}
	if got := persistedLaunchers(nil); got == nil {
		t.Fatal("persistedLaunchers(nil) must store an empty list, not null")
	}
}

// The model policy: fixed refuses an unlisted model, passthrough runs it with a notice; an old channel without a
// policy reads as passthrough with no models and fixed with some.
func TestChannelModelPolicy(t *testing.T) {
	d := testDecl()
	if v := d.judge(proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "other"}, ""); !v.blocked() || reasonCodes(v)[0] != proto.ReasonModelNotOffered {
		t.Fatalf("listed models without a policy are fixed: %+v", v)
	}
	gw := d.channels["gw"]
	gw.ModelPolicy = &proto.ModelPolicy{Mode: proto.ModelPolicyPassthrough}
	d.channels["gw"] = gw
	v := d.judge(proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "other"}, "")
	if v.blocked() || v.level() != proto.CombinationNotice || !slices.Contains(reasonCodes(v), proto.ReasonModelUnlisted) || v.wireModel != "other" {
		t.Fatalf("passthrough = %+v", v)
	}
	if got := proto.EffectiveModelPolicy(nil, nil); got != proto.ModelPolicyPassthrough {
		t.Fatalf("no models, no policy = %s", got)
	}
}

// Claude Code on a gateway that serves Gemini over Messages: the protocols meet, the families do not, so it is an
// experimental bridge (allowed, with a notice); the effort travels as the model id's suffix and not as --effort.
func TestCrossFamilyBridgeAndSuffixEffort(t *testing.T) {
	d := execDecl{runtimes: mergeRuntimeCaps(builtinRuntimeCaps(), nil), channels: map[string]proto.ChannelSupply{},
		machines: map[string]proto.MachineReadiness{}}
	d.channels["ag"] = proto.ChannelSupply{Name: "ag", Kind: proto.ChannelManaged,
		Endpoints:   []proto.WireProtocol{proto.ProtocolAnthropicMessages, proto.ProtocolOpenAIResponses, proto.ProtocolGeminiNative},
		ModelPolicy: &proto.ModelPolicy{Mode: proto.ModelPolicyPassthrough},
		Models: []proto.ChannelModel{{Canonical: "gemini-4-neon", Efforts: []string{"high", "xhigh"},
			EffortWire: &proto.EffortWire{Via: proto.EffortModelSuffix, Map: map[string]string{"xhigh": "gemini-4-neon-xhigh"}}}}}
	d.channels = runnableRuntimes(d.channels, d.runtimes)
	if got := d.channels["ag"].Runtimes; !slices.Equal(got, []string{"agy", "claude", "codex", "omp"}) {
		t.Fatalf("runtimes by protocol = %v", got)
	}
	v := d.judge(proto.ExecutionSpec{Runtime: "claude", Channel: "ag", Model: "gemini-4-neon", Effort: "xhigh"}, "")
	if v.blocked() || v.tier != proto.EdgeBridgedExperimental || !slices.Contains(reasonCodes(v), proto.ReasonBridgedExperimental) ||
		v.wireModel != "gemini-4-neon-xhigh" || v.wireEffort != "" || v.launcher != "" {
		t.Fatalf("claude running gemini = %+v", v)
	}
	if v := d.judge(proto.ExecutionSpec{Runtime: "claude", Channel: "ag", Model: "gemini-4-neon-high"}, ""); v.spec.Model != "gemini-4-neon" ||
		v.spec.Effort != "high" || v.wireModel != "gemini-4-neon-high" {
		t.Fatalf("a suffixed id = %+v", v)
	}
	if v := d.judge(proto.ExecutionSpec{Runtime: "agy", Channel: "ag", Model: "gemini-4-neon"}, ""); v.tier == proto.EdgeBridgedExperimental || v.blocked() {
		t.Fatalf("agy running gemini = %+v", v)
	}
	if v := d.resolve(proto.ExecutionSpec{Channel: "ag", Model: "gemini-4-neon"}, ""); v.spec.Runtime != "agy" {
		t.Fatalf("resolve prefers the family's own runtime: %+v", v)
	}
	if v := d.judge(proto.ExecutionSpec{Runtime: "pi", Channel: "ag"}, ""); reasonCodes(v)[0] != proto.ReasonRuntimeUnmanaged {
		t.Fatalf("an unmanaged runtime = %+v", v)
	}
}

// Four launchers of the same gateway (Claude Code, Codex, Antigravity, a direct Messages API) fold into one channel of
// three protocols: their names stay their runtimes' aliases, their addresses their protocols'.
func TestReplaceLaunchersMergesIntoOneMultiProtocolChannel(t *testing.T) {
	s, mux := launcherTestService(t)
	ctx := context.Background()
	for _, l := range []string{
		`{"name":"gate","base_url":"https://gate.example.com","model":"m1","small_model":"m1-small","compact_window":150000,"api_key":"` + fakeKey + `"}`,
		`{"name":"gate-codex","agent":"codex","base_url":"https://gate.example.com/v1","model":"gpt-x","args":["--search"],"api_key":"` + fakeKey + `"}`,
		`{"name":"agy-gate","agent":"agy","base_url":"https://gate.example.com/gemini","model":"gemini-4-neon","api_key":"` + fakeKey + `"}`,
		`{"name":"gate_api","kind":"api","api":"messages","base_url":"https://gate.example.com","model":"m1","api_key":"` + fakeKey + `"}`,
	} {
		if code, raw := launcherCall(t, mux, "POST", "/api/v1/launchers", l); code != 200 {
			t.Fatal(code, raw)
		}
	}
	body := `{"base_url":"https://gate.example.com","endpoints":[{"protocol":"anthropic_messages"},{"protocol":"openai_responses"},{"protocol":"gemini_native"}],
		"model_policy":{"mode":"passthrough"},"replace_launchers":["gate","gate-codex","agy-gate","gate_api"]}`
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/channels/gate", body); code != 200 {
		t.Fatal(code, raw)
	}
	want := map[string]string{"gate": "https://gate.example.com", "gate-codex": "https://gate.example.com/v1",
		"agy-gate": "https://gate.example.com/gemini", "gate_api": "https://gate.example.com"}
	for name, url := range want {
		l, ok := s.managedNamed(ctx, name)
		if !ok || l.channelAlias != "gate" || l.BaseURL != url || l.KeySealed == "" {
			t.Fatalf("%s = %+v %v", name, l, ok)
		}
	}
	if l, _ := s.managedNamed(ctx, "gate_api"); l.Kind != "api" {
		t.Fatalf("the direct API stays one: %+v", l)
	}
	// The launch tuning of each folded launcher lives on in its alias, so older computers start it as before.
	if l, _ := s.managedNamed(ctx, "gate"); l.SmallModel != "m1-small" || l.CompactWindow != 150000 {
		t.Fatalf("claude alias lost its tuning: %+v", l.ManagedLauncher)
	}
	if l, _ := s.managedNamed(ctx, "gate-codex"); !slices.Equal(l.Args, []string{"--search"}) {
		t.Fatalf("codex alias lost its args: %+v", l.ManagedLauncher)
	}
	if l, _ := s.managedNamed(ctx, "gate-omp"); l.SmallModel != "" || l.CompactWindow != 0 || len(l.Args) != 0 {
		t.Fatalf("a runtime never folded takes no other runtime's tuning: %+v", l.ManagedLauncher)
	}
	// Saving the channel again, as an older client does with bindings naming only the alias, keeps the tuning.
	resave := `{"base_url":"https://gate.example.com","endpoints":[{"protocol":"anthropic_messages"},{"protocol":"openai_responses"},{"protocol":"gemini_native"}],
		"model_policy":{"mode":"passthrough"},"bindings":[{"runtime":"claude","alias":"gate"},{"runtime":"codex","alias":"gate-codex"}]}`
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/channels/gate", resave); code != 200 {
		t.Fatal(code, raw)
	}
	if l, _ := s.managedNamed(ctx, "gate"); l.SmallModel != "m1-small" || l.CompactWindow != 150000 {
		t.Fatalf("a resave dropped claude's tuning: %+v", l.ManagedLauncher)
	}
	if l, _ := s.managedNamed(ctx, "gate-codex"); !slices.Equal(l.Args, []string{"--search"}) {
		t.Fatalf("a resave dropped codex's args: %+v", l.ManagedLauncher)
	}
	if l, ok := s.managedNamed(ctx, "gate-omp"); !ok || l.Agent != "omp" {
		t.Fatalf("omp speaks Messages and runs on the channel too: %+v %v", l, ok)
	}
	d := s.execDecl(ctx)
	if sup := d.channels["gate"]; sup.Runtime != "" || !slices.Equal(sup.Runtimes, []string{"agy", "claude", "codex", "omp"}) {
		t.Fatalf("one channel, every runtime by protocol: %+v", sup)
	}
	// A second launcher of a runtime already folded is refused.
	if code, raw := launcherCall(t, mux, "POST", "/api/v1/launchers", `{"name":"gate2","base_url":"https://gate.example.com","model":"m1"}`); code != 200 {
		t.Fatal(code, raw)
	}
	again := strings.Replace(body, `"replace_launchers":["gate","gate-codex","agy-gate","gate_api"]`, `"replace_launchers":["gate2"]`, 1)
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/channels/gate", strings.Replace(again, `"replace_launchers":["gate2"]`, `"replace_launchers":["gate2","gate2"]`, 1)); code != 400 {
		t.Fatalf("folded twice = %d %s", code, raw)
	}
}

// The alias an older computer reads carries the launch tuning kept for its slot, and keepAliasName keeps it when a
// name without tuning replaces it.
func TestChannelAliasKeepsLaunchTuning(t *testing.T) {
	caps := mergeRuntimeCaps(builtinRuntimeCaps(), nil)
	c := storedChannel{Name: "gw", BaseURL: "https://gw.example.com",
		Endpoints: []proto.ChannelEndpoint{{Protocol: proto.ProtocolAnthropicMessages}, {Protocol: proto.ProtocolOpenAIResponses}}}
	c.keepAliasName(channelAliasName{Runtime: "claude", Name: "gw", SmallModel: "s", CompactWindow: 120000})
	c.keepAliasName(channelAliasName{Runtime: "codex", Name: "gw-cx", Args: []string{"--x"}})
	c.keepAliasName(channelAliasName{Runtime: "claude", Name: "gw", Model: "m2"})
	got := map[string]storedLauncher{}
	for _, r := range c.runs(caps) {
		got[r.Name] = c.alias(r)
	}
	if l := got["gw"]; l.SmallModel != "s" || l.CompactWindow != 120000 || l.Model != "m2" {
		t.Fatalf("claude alias = %+v", l.ManagedLauncher)
	}
	if l := got["gw-cx"]; !slices.Equal(l.Args, []string{"--x"}) || l.SmallModel != "" {
		t.Fatalf("codex alias = %+v", l.ManagedLauncher)
	}
	got["gw-cx"].Args[0] = "changed"
	if r := c.AliasNames[slices.IndexFunc(c.AliasNames, func(n channelAliasName) bool { return n.Name == "gw-cx" })]; r.Args[0] != "--x" {
		t.Fatalf("the alias shares the channel's args: %+v", r)
	}
}

// A channel stored with bindings (before endpoints had fields) reads as endpoints and alias names: the names, the
// per-binding Base URL and a direct API binding all survive.
func TestLegacyStoredBindingsRead(t *testing.T) {
	caps := mergeRuntimeCaps(builtinRuntimeCaps(), nil)
	var c storedChannel
	raw := `{"name":"gw","base_url":"https://gw.example.com","endpoints":["anthropic_messages","openai_responses"],
		"bindings":[{"runtime":"codex","alias":"gw-cx","base_url":"https://gw.example.com/v1"},{"api":"messages","alias":"gw-api","runtime":""}]}`
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		t.Fatal(err)
	}
	runs := c.runs(caps)
	names := map[string]channelRun{}
	for _, r := range runs {
		names[r.Name] = r
	}
	if r := names["gw-cx"]; r.Runtime != "codex" || r.baseURL != "https://gw.example.com/v1" {
		t.Fatalf("codex = %+v (%+v)", r, runs)
	}
	if r := names["gw-api"]; r.API != "messages" || r.protocol != proto.ProtocolAnthropicMessages {
		t.Fatalf("direct API = %+v", r)
	}
	if _, ok := names["gw-claude"]; !ok {
		t.Fatalf("claude speaks Messages and runs under the default name: %+v", runs)
	}
	v := c.view(caps)
	if out, _ := json.Marshal(v); strings.Contains(string(out), `"bindings"`) || len(v.Aliases) != len(runs) {
		t.Fatalf("view = %s", out)
	}
}

func TestCatalogHydratesNativeModelsAndAssistantPurpose(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := context.Background()
	f.devices = []Device{{ID: "server", Name: "Mac Studio", Online: true, Reachable: true, ClaudeVersion: "2.1.0"}}
	setSeen := func(ls []proto.Launcher) {
		s.models.zshrcMu.Lock()
		s.models.zshrc = map[string][]proto.Launcher{"server": ls}
		s.models.zshrcSync = map[string]LauncherSync{"server": {Machine: "server", Name: "Mac Studio"}}
		s.models.zshrcMu.Unlock()
	}
	setSeen([]proto.Launcher{
		{Name: "claude", Agent: "claude", Assistant: true},
		{Name: "codex", Agent: "codex", Assistant: true},
		{Name: "agy", Agent: "agy", Assistant: false},
		{Name: "omp", Agent: "omp", Assistant: false},
	})
	f.answerNode(assistantwire.DeviceLaunchersModels, func(_ string, raw json.RawMessage) (any, error) {
		var req struct{ Name string }
		_ = json.Unmarshal(raw, &req)
		if req.Name == "codex" {
			return proto.LauncherModels{
				Agent: "codex",
				Models: []proto.AgentModel{
					{ID: "gpt-6.2-sol", Name: "GPT-6.2 Sol", Default: true, Efforts: []string{"low", "medium", "high", "ultra"}, DefaultEffort: "low"},
					{ID: "gpt-6.1-terra", Name: "GPT-6.1 Terra", Efforts: []string{"low", "high"}, DefaultEffort: "high"},
				},
			}, nil
		}
		return proto.LauncherModels{
			Agent: "claude",
			Models: []proto.AgentModel{
				{ID: "claude-opus-4-6", Name: "Claude Opus 4.6", Efforts: []string{"low", "high", "max"}},
				{ID: "claude-haiku-4-5", Name: "Claude Haiku 4.5"},
			},
		}, nil
	})
	for _, launcher := range []string{"codex", "claude"} {
		if _, err := s.askLauncherModels(ctx, "server", launcher, false); err != nil {
			t.Fatal(err)
		}
	}

	code, body := launcherCall(t, s, "GET", "/api/v1/execution/catalog?machine=server&purpose=assistant", "")
	if code != 200 {
		t.Fatalf("catalog = %d %s", code, body)
	}
	var cat proto.ExecutionCatalog
	if err := json.Unmarshal([]byte(body), &cat); err != nil {
		t.Fatal(err)
	}
	var nativeCodex *proto.ChannelSupply
	for i := range cat.Channels {
		if cat.Channels[i].Name == proto.NativeChannel("codex") {
			nativeCodex = &cat.Channels[i]
			break
		}
	}
	if nativeCodex == nil || len(nativeCodex.Models) != 2 {
		t.Fatalf("native:codex channel = %+v", nativeCodex)
	}
	if nativeCodex.Models[0].Canonical != "gpt-6.2-sol" || nativeCodex.Models[0].Name != "GPT-6.2 Sol" || nativeCodex.Models[0].DefaultEffort != "low" ||
		!slices.Equal(nativeCodex.Models[0].Efforts, []string{"low", "medium", "high", "ultra"}) {
		t.Fatalf("hydrated codex model = %+v", nativeCodex.Models[0])
	}
	if nativeCodex.ModelPolicy == nil || nativeCodex.ModelPolicy.Mode != proto.ModelPolicyPassthrough {
		t.Fatalf("native:codex policy = %+v, want passthrough", nativeCodex.ModelPolicy)
	}

	var solEfforts []string
	var agyVerdict, ompVerdict, claudeHaiku *proto.CombinationVerdict
	for i := range cat.Verdicts {
		c := &cat.Verdicts[i]
		if c.Spec.Channel == proto.NativeChannel("codex") && c.Spec.Model == "gpt-6.2-sol" && c.Recommended {
			solEfforts = append(solEfforts, c.Spec.Effort)
		}
		if c.Spec.Channel == proto.NativeChannel("claude") && c.Spec.Model == "claude-haiku-4-5" {
			claudeHaiku = c
		}
		if c.Spec.Runtime == "agy" {
			agyVerdict = c
		}
		if c.Spec.Runtime == "omp" {
			ompVerdict = c
		}
	}
	if !slices.Equal(solEfforts, []string{"low", "medium", "high", "ultra"}) {
		t.Fatalf("expanded codex efforts = %v", solEfforts)
	}
	if claudeHaiku == nil || claudeHaiku.Level != proto.CombinationAllowed || claudeHaiku.Spec.Effort != "" {
		t.Fatalf("claude haiku without efforts = %+v", claudeHaiku)
	}
	if agyVerdict == nil || agyVerdict.Level != proto.CombinationBlocked || agyVerdict.Recommended || len(agyVerdict.Reasons) == 0 || agyVerdict.Reasons[0].Code != proto.ReasonNotAssistantCapable {
		t.Fatalf("disconnected agy in assistant catalog = %+v", agyVerdict)
	}
	if len(agyVerdict.Alternatives) == 0 || !slices.ContainsFunc(agyVerdict.Alternatives, func(alt proto.ExecutionSpec) bool {
		return alt.Runtime == "codex" || alt.Runtime == "claude"
	}) {
		t.Fatalf("disconnected agy alternatives = %+v, want runnable assistant alternatives", agyVerdict.Alternatives)
	}
	if ompVerdict == nil || ompVerdict.Level != proto.CombinationBlocked || ompVerdict.Reasons[0].Code != proto.ReasonNotAssistantCapable {
		t.Fatalf("omp in assistant catalog = %+v", ompVerdict)
	}

	// Custom unlisted model on passthrough hydrated native:codex runs with notice, not blocked as model_not_offered.
	code, body = launcherCall(t, s, "POST", "/api/v1/execution/validate", `{"spec":{"runtime":"codex","channel":"native:codex","model":"custom-model"},"machine":"server","purpose":"assistant"}`)
	if code != 200 {
		t.Fatal(code, body)
	}
	var customVerdict proto.CombinationVerdict
	if err := json.Unmarshal([]byte(body), &customVerdict); err != nil {
		t.Fatal(err)
	}
	if customVerdict.Level == proto.CombinationBlocked {
		t.Fatalf("unlisted model on native:codex blocked = %+v", customVerdict)
	}

	// Disconnected agy validates as blocked with assistant alternatives when purpose=assistant, allowed otherwise.
	code, body = launcherCall(t, s, "POST", "/api/v1/execution/validate", `{"spec":{"runtime":"agy","channel":"native:agy"},"machine":"server","purpose":"assistant"}`)
	if code != 200 {
		t.Fatal(code, body)
	}
	var v proto.CombinationVerdict
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatal(err)
	}
	if v.Level != proto.CombinationBlocked || len(v.Reasons) == 0 || v.Reasons[0].Code != proto.ReasonNotAssistantCapable || len(v.Alternatives) == 0 {
		t.Fatalf("validate agy assistant = %+v", v)
	}
	code, body = launcherCall(t, s, "POST", "/api/v1/execution/validate", `{"spec":{"runtime":"agy","channel":"native:agy"},"machine":"server"}`)
	if code != 200 {
		t.Fatal(code, body)
	}
	if err := json.Unmarshal([]byte(body), &v); err != nil || v.Level != proto.CombinationAllowed {
		t.Fatalf("validate agy without purpose = %+v (%v)", v, err)
	}

	// When companion connects (Assistant: true), agy becomes allowed for assistant too.
	setSeen([]proto.Launcher{
		{Name: "claude", Agent: "claude", Assistant: true},
		{Name: "codex", Agent: "codex", Assistant: true},
		{Name: "agy", Agent: "agy", Assistant: true},
	})
	code, body = launcherCall(t, s, "POST", "/api/v1/execution/validate", `{"spec":{"runtime":"agy","channel":"native:agy"},"machine":"server","purpose":"assistant"}`)
	if code != 200 {
		t.Fatal(code, body)
	}
	if err := json.Unmarshal([]byte(body), &v); err != nil || v.Level != proto.CombinationAllowed {
		t.Fatalf("connected agy assistant = %+v (%v)", v, err)
	}
}
