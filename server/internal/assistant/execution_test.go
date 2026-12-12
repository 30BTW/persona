//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func reasonCodes(v models.ExecVerdict) []proto.CombinationReasonCode {
	var out []proto.CombinationReasonCode
	for _, r := range v.Reasons {
		out = append(out, r.Code)
	}
	return out
}

// One channel, one key, one scope: two runtimes run it through two launcher aliases, which every launcher reader
// sees and launchers.managed never keeps; they are edited only through the channel.
func TestSharedChannelAliases(t *testing.T) {
	s, mux := launcherTestService(t)
	ctx := context.Background()
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/channels/gw", testChannel); code != 200 {
		t.Fatal(code, raw)
	}
	list := s.models().StoredLaunchers(ctx)
	if len(list) != 3 || list[2].Name != "gw-omp" || list[2].Agent != "omp" {
		t.Fatalf("aliases = %+v, want the two named ones and omp, which speaks Messages too", list)
	}
	for _, l := range list {
		if l.ChannelAlias != "gw" || l.Channel != "gw" || l.KeySealed == "" || l.KeySealed != list[0].KeySealed || l.BaseURL != "https://gw.example.com" {
			t.Fatalf("alias %s = %+v", l.Name, l)
		}
	}
	if list[1].Agent != "codex" || list[1].Model != "m1" || list[0].Agent != "" {
		t.Fatalf("bindings = %+v", list)
	}
	var raw []json.RawMessage
	if _, err := s.store().Setting(ctx, models.LaunchersManagedKey, &raw); err != nil || len(raw) != 0 {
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
	if l, ok := s.models().ManagedNamed(ctx, "gw-codex"); !ok || l.Model != "m1" {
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

// A channel's own quota source is its aliases' usage pool; an admission group's quota_pool still wins.
func TestChannelQuotaHeadroom(t *testing.T) {
	s, d := routingRig(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 27, 7, 0, 0, 0, time.UTC)
	in := proto.ChannelConfig{Name: "gw", BaseURL: "https://gw.example.com", Endpoints: []proto.ChannelEndpoint{{Protocol: proto.ProtocolOpenAIResponses}},
		Quota:          &proto.ChannelQuota{Source: "pool-a", Provider: "codex"},
		Models:         []proto.ChannelModel{{Canonical: "gpt-x", QuotaPool: "gpt"}},
		LegacyBindings: []proto.LegacyChannelBinding{{Runtime: "codex", Alias: "gw-codex"}}}
	if err := s.models().SaveChannel(ctx, in, nil); err != nil {
		t.Fatal(err)
	}
	a := proto.UsageAccount{ID: "a", Provider: "codex", Ref: "pool-a:1", SampledAt: now,
		Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 10, "gpt")}}
	b := proto.UsageAccount{ID: "b", Provider: "codex", Ref: "pool-b:1", SampledAt: now,
		Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 0, "")}}
	d.accounts = []proto.UsageAccount{a, b}
	got := s.models().CandidateHeadroomAt(ctx, d.accounts, "m1", "gw-codex", "gpt-x", now)
	if !got.Known || got.Accounts != 1 || math.Abs(got.H-0.07) > 1e-9 {
		t.Fatalf("channel pool headroom = %+v, want pool-a's 7 points", got)
	}
	withLauncherGroups(s, models.LauncherGroup{Name: "g", Launchers: []string{"gw-codex"}, Cap: 2,
		QuotaPool: &models.GatewayQuotaPool{Source: "pool-b", Provider: "codex"}})
	got = s.models().CandidateHeadroomAt(ctx, d.accounts, "m1", "gw-codex", "gpt-x", now)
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
	tiers := map[string]models.ModelTier{"dev": {Runtime: "codex", Channel: "gw", Model: "m1"},
		"old": {Launcher: "gw-claude", Model: "m1"}}
	if err := s.models().ProjectTiers(ctx, tiers); err != nil {
		t.Fatal(err)
	}
	if tiers["dev"].Launcher != "gw-codex" || tiers["old"].Runtime != "" || tiers["old"].Launcher != "gw-claude" {
		t.Fatalf("projected = %+v", tiers)
	}
	if err := s.models().ProjectTiers(ctx, map[string]models.ModelTier{"x": {Runtime: "agy", Channel: "gw"}}); err == nil {
		t.Fatal("agy on gw projected")
	}
	list := s.models().ReprojectCandidates(ctx, []models.TierCandidate{{Launcher: "renamed", Runtime: "codex", Channel: "gw"}, {Launcher: "plain"}})
	if list[0].Launcher != "gw-codex" || list[1].Launcher != "plain" {
		t.Fatalf("reprojected = %+v", list)
	}
	p := models.ModelPick{Launcher: "gw-codex", Runtime: "codex", Channel: "gw"}
	if w := p.ProtoPick(); w.Runtime != "codex" || w.Channel != "gw" || w.Launcher != "gw-codex" {
		t.Fatalf("pick wire = %+v", w)
	}
	// The spec is the identity: given with a launcher, the dimensions win and the launcher is their alias.
	in, err := s.models().ProjectPick(ctx, "sid", "", proto.ModelPick{Launcher: "gw-claude", Runtime: "codex", Channel: "gw"})
	if err != nil || in.Runtime != "codex" || in.Channel != "gw" || in.Launcher != "gw-codex" {
		t.Fatalf("the dimensions win over a launcher given: %+v %v", in, err)
	}
	// A launcher alone (an older client) is read as the spec it stands for.
	if in, err = s.models().ProjectPick(ctx, "sid", "", proto.ModelPick{Launcher: "gw-claude", Model: "m1"}); err != nil ||
		in.Runtime != "claude" || in.Channel != "gw" || in.Model != "m1" {
		t.Fatalf("a launcher alone = %+v %v", in, err)
	}
	if _, err = s.models().ProjectPick(ctx, "sid", "", proto.ModelPick{Launcher: "gw-claude", Channel: "other"}); err == nil {
		t.Fatal("an unknown channel was picked through a launcher")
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
	s.models().KeepLastGood(ctx, "sid-1", g)
	var stored map[string]proto.LastGoodSpec
	if _, err := s.store().Setting(ctx, models.LastGoodKey, &stored); err != nil || stored["sid-1"].Spec.Channel != "gw" {
		t.Fatalf("stored = %+v %v", stored, err)
	}
	// The same execution a minute later is not written again.
	later := g
	later.At = at.Add(time.Minute)
	s.models().KeepLastGood(ctx, "sid-1", later)
	if got, _ := s.models().LastGoodOf(ctx, "sid-1"); !got.At.Equal(at) {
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

func TestCatalogHydratesNativeModelsAndAssistantPurpose(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := context.Background()
	f.devices = []Device{{ID: "server", Name: "Mac Studio", Online: true, Reachable: true, ClaudeVersion: "2.1.0"}}
	setSeen := func(ls []proto.Launcher) {
		s.models().ModelsConfigState().ZshrcMu.Lock()
		s.models().ModelsConfigState().Zshrc = map[string][]proto.Launcher{"server": ls}
		s.models().ModelsConfigState().ZshrcSync = map[string]models.LauncherSync{"server": {Machine: "server", Name: "Mac Studio"}}
		s.models().ModelsConfigState().ZshrcMu.Unlock()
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
		if _, err := s.models().AskLauncherModels(ctx, "server", launcher, false); err != nil {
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

func TestClaudeTierPicksSaveAndRunTheCanonicalModel(t *testing.T) {
	s, _ := pickFixture(t)
	ctx := t.Context()
	launcher := proto.ManagedLauncher{
		Name: "gw", OpusModel: "claude-opus-5-5", SonnetModel: "claude-sonnet-5-5",
		HaikuModel: "claude-haiku-5-5", FableModel: "claude-fable-5-2",
		Models: []proto.ProviderModel{
			{ID: "claude-opus-5-5"}, {ID: "claude-sonnet-5-5"}, {ID: "claude-haiku-5-5"}, {ID: "claude-fable-5-2"},
			{ID: "claude-opus-4-6"}, {ID: "claude-opus-5-5[1m]"}, {ID: "opusplan"}, {ID: "vendor/custom-model"},
		},
	}
	putLaunchers(t, s, models.StoredLauncher{ManagedLauncher: launcher})
	pickerNames(t, s, "assistant")

	for _, tc := range []struct{ input, want string }{
		{"opus", "claude-opus-5-5"}, {"sonnet", "claude-sonnet-5-5"}, {"haiku", "claude-haiku-5-5"}, {"fable", "claude-fable-5-2"},
		{"claude-opus-4-6", "claude-opus-4-6"}, {"default", ""}, {"opusplan", "opusplan"},
		{"opus[1m]", "claude-opus-5-5[1m]"}, {"claude-opus-5-5[1m]", "claude-opus-5-5[1m]"}, {"vendor/custom-model", "vendor/custom-model"},
	} {
		t.Run(tc.input, func(t *testing.T) {
			for _, pick := range []proto.ModelPick{
				{Launcher: "gw", Model: tc.input, Effort: "high"},
				{Runtime: "claude", Channel: "gw", Model: tc.input, Effort: "high"},
			} {
				body, err := json.Marshal(pick)
				if err != nil {
					t.Fatal(err)
				}
				r := putPick(t, s, "main", string(body))
				var got struct {
					ModelPick proto.ModelPick `json:"model_pick"`
				}
				if r.Code != http.StatusOK || json.Unmarshal(r.Body.Bytes(), &got) != nil {
					t.Fatalf("PUT %s: %d %s", body, r.Code, r.Body.String())
				}
				want := proto.ModelPick{Launcher: "gw", Runtime: "claude", Channel: "gw", Model: tc.want, Effort: "high"}
				p, ok := s.models().ModelPickOf(ctx, "server", "main")
				if saved := p.ProtoPick(); !ok || got.ModelPick != want || saved == nil || *saved != want {
					t.Fatalf("response %+v, saved %+v, want %+v", got.ModelPick, p, want)
				}
				if tc.want == "" {
					continue // following the configured default sends no explicit model in the pick
				}
				params := map[string]any{}
				err = s.models().ApplyPick(ctx, params, p)
				turn, ok := params["exec"].(proto.ExecTurn)
				if err != nil || !ok || params["model"] != tc.want || turn.Spec.Model != tc.want || turn.WireModel != tc.want {
					t.Fatalf("turn for %+v: %+v, %v", p, params, err)
				}
			}
		})
	}
}

func TestExecutionRecommendationsRespectOwnServiceSkip(t *testing.T) {
	s, f := pickFixture(t)
	ctx := t.Context()
	f.devices = []Device{
		{ID: "server", Online: true, ClaudeVersion: "2.1.0"},
		{ID: "other", Online: true, ClaudeVersion: "2.1.0"},
	}
	const model = "claude-opus-5-5"
	for _, setting := range []string{proto.OwnServiceSkip, "use", ""} {
		for _, own := range []proto.OwnServiceState{{Known: true, Own: true}, {Known: true}, {}} {
			l := proto.ManagedLauncher{Name: "gw", OwnService: setting, OpusModel: model, Models: []proto.ProviderModel{{ID: model}}}
			putLaunchers(t, s, models.StoredLauncher{ManagedLauncher: l})
			s.models().ModelsConfigState().OwnMu.Lock()
			s.models().ModelsConfigState().Own = map[string]models.OwnSeen{"server/claude": {St: own, At: time.Now()}}
			s.models().ModelsConfigState().OwnMu.Unlock()
			d := s.models().ExecDeclFor(ctx, "assistant")
			recommended := func(machine string) bool {
				return slices.ContainsFunc(d.Verdicts(machine, i18n.Lang("en")), func(v proto.CombinationVerdict) bool {
					return v.Spec.Channel == "gw" && v.Recommended
				})
			}
			blocked := setting == proto.OwnServiceSkip && own.Known && own.Own
			if recommended("server") == blocked || !recommended("other") {
				t.Fatalf("own service %q, %+v: server %+v, other %+v", setting, own, d.Machines["server"], d.Machines["other"])
			}
			if blocked {
				r := putPick(t, s, "main", `{"runtime":"claude","channel":"gw","model":"opus"}`)
				code, message := errorBody(t, r)
				if r.Code != http.StatusConflict || code != proto.CodeLauncherOwnService || !strings.Contains(message, "Claude Code") {
					t.Fatalf("explicit skipped launcher: %d %s", r.Code, r.Body.String())
				}
			}
		}
	}
}

// A computer whose shell defines another Claude launcher omits plain "claude" from launchers.list while reporting
// claude_version in node.info (#4660). The execution layer must still expose native:claude and the "claude" alias,
// allow starting an Agent on plain claude, and omit native:claude on computers that do not report claude_version.
func TestNativeClaudeChannelFromClaudeVersion(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := context.Background()
	now := time.Now().UTC()
	f.devices = []Device{
		{ID: "box-alias", Name: "Workstation", Online: true, Reachable: true, ClaudeVersion: "2.1.322"},
		{ID: "box-no-version", Name: "No Claude", Online: true, Reachable: true},
		{ID: "box-empty-synced", Name: "Fresh Synced", Online: true, Reachable: true, ClaudeVersion: "2.1.322"},
		{ID: "box-unsynced", Name: "Fresh Unsynced", Online: true, Reachable: true, ClaudeVersion: "2.1.322"},
		{ID: "box-listed", Name: "Plain Listed", Online: true, Reachable: true, ClaudeVersion: "2.1.322"},
	}
	for _, dev := range f.devices {
		f.sessions[dev.ID] = nil
	}
	f.zshrc = map[string][]proto.Launcher{
		"box-alias": {
			{Name: "work-claude", BaseURL: "https://gw.example.com", Source: "zshrc"},
			{Name: "agy", Agent: "agy", Source: "agy"},
		},
		"box-no-version": {
			{Name: "work-claude", BaseURL: "https://gw.example.com", Source: "zshrc"},
		},
		"box-empty-synced": {},
		"box-listed": {
			{Name: "claude", Agent: "claude", Model: "claude-sonnet-4-6"},
		},
	}
	s.models().ModelsConfigState().ZshrcMu.Lock()
	s.models().ModelsConfigState().Zshrc = map[string][]proto.Launcher{
		"box-alias":        f.zshrc["box-alias"],
		"box-no-version":   f.zshrc["box-no-version"],
		"box-empty-synced": {},
		"box-listed":       f.zshrc["box-listed"],
	}
	s.models().ModelsConfigState().ZshrcSync = map[string]models.LauncherSync{
		"box-alias":        {Machine: "box-alias", Name: "Workstation", State: "ok", SyncedAt: &now},
		"box-no-version":   {Machine: "box-no-version", Name: "No Claude", State: "ok", SyncedAt: &now},
		"box-empty-synced": {Machine: "box-empty-synced", Name: "Fresh Synced", State: "ok", SyncedAt: &now},
		"box-listed":       {Machine: "box-listed", Name: "Plain Listed", State: "ok", SyncedAt: &now},
	}
	s.models().ModelsConfigState().ZshrcMu.Unlock()

	f.answerNode(assistantwire.DeviceLaunchersModels, func(machine string, raw json.RawMessage) (any, error) {
		var req struct{ Name string }
		_ = json.Unmarshal(raw, &req)
		if machine == "box-alias" && req.Name == "claude" {
			return proto.LauncherModels{
				Agent: "claude",
				Models: []proto.AgentModel{
					{ID: "claude-opus-4-6", Name: "Claude Opus 4.6", Efforts: []string{"low", "high"}},
				},
			}, nil
		}
		return proto.LauncherModels{}, nil
	})
	if _, err := s.models().AskLauncherModels(ctx, "box-alias", "claude", false); err != nil {
		t.Fatal(err)
	}

	d := s.models().ExecDecl(ctx)

	// 1. Computer with another Claude alias + claude_version gets native:claude and hydrated models.
	nativeCh, ok := d.Channels[proto.NativeChannel("claude")]
	if !ok || nativeCh.Kind != proto.ChannelNative || nativeCh.Runtime != "claude" {
		t.Fatalf("native:claude channel = %+v (ok=%v)", nativeCh, ok)
	}
	if len(nativeCh.Models) != 1 || nativeCh.Models[0].Canonical != "claude-opus-4-6" {
		t.Fatalf("native:claude hydrated models = %+v", nativeCh.Models)
	}
	mrAlias := d.Machines["box-alias"]
	if !mrAlias.Known || !slices.Contains(mrAlias.Runtimes, "claude") || !slices.Contains(mrAlias.Channels, proto.NativeChannel("claude")) ||
		!slices.Contains(mrAlias.Channels, proto.ShellChannel("work-claude")) {
		t.Fatalf("box-alias readiness = %+v", mrAlias)
	}

	// Validate route accepts native:claude on box-alias (both default and assistant purpose).
	for _, body := range []string{
		`{"spec":{"runtime":"claude","channel":"native:claude"},"machine":"box-alias"}`,
		`{"spec":{"runtime":"claude","channel":"native:claude"},"machine":"box-alias","purpose":"assistant"}`,
	} {
		code, resp := launcherCall(t, s, "POST", "/api/v1/execution/validate", body)
		if code != 200 {
			t.Fatalf("validate(%s) = %d %s", body, code, resp)
		}
		var v proto.CombinationVerdict
		if err := json.Unmarshal([]byte(resp), &v); err != nil {
			t.Fatal(err)
		}
		if v.Level != proto.CombinationAllowed {
			t.Fatalf("validate(%s) = %+v, want allowed", body, v)
		}
	}

	// Catalog route lists native:claude, the "claude" alias, and an allowed verdict on box-alias.
	code, catBody := launcherCall(t, s, "GET", "/api/v1/execution/catalog?machine=box-alias", "")
	if code != 200 {
		t.Fatalf("catalog = %d %s", code, catBody)
	}
	var cat proto.ExecutionCatalog
	if err := json.Unmarshal([]byte(catBody), &cat); err != nil {
		t.Fatal(err)
	}
	claudeAliases := 0
	for _, a := range cat.Aliases {
		if a.Launcher == "claude" {
			claudeAliases++
		}
	}
	if claudeAliases != 1 {
		t.Fatalf("claude alias count = %d, want 1 (%+v)", claudeAliases, cat.Aliases)
	}
	foundAllowed := false
	for _, v := range cat.Verdicts {
		if v.Spec.Runtime == "claude" && v.Spec.Channel == proto.NativeChannel("claude") && v.Level == proto.CombinationAllowed {
			foundAllowed = true
			break
		}
	}
	if !foundAllowed {
		t.Fatalf("catalog verdicts missing allowed native:claude on box-alias: %+v", cat.Verdicts)
	}

	// AgentStartParams with launcher="claude" succeeds on box-alias even though node's launchers.list omits claude.
	startParams, err := s.AgentStartParams(ctx, AgentStartParams{
		MachineID: "box-alias",
		Params:    map[string]any{"cwd": "/home/me/project", "launcher": "claude"},
		Lang:      "en",
	})
	if err != nil {
		t.Fatalf("AgentStartParams(box-alias, claude): %v", err)
	}
	if startParams["launcher"] != "claude" {
		t.Fatalf("AgentStartParams launcher = %v, want claude", startParams["launcher"])
	}

	// 2. Computer without claude_version (only a shell alias) does NOT get native:claude.
	mrNoVer := d.Machines["box-no-version"]
	if slices.Contains(mrNoVer.Channels, proto.NativeChannel("claude")) {
		t.Fatalf("box-no-version unexpectedly has native:claude: %+v", mrNoVer)
	}
	vNoVer := d.Judge(proto.ExecutionSpec{Runtime: "claude", Channel: proto.NativeChannel("claude")}, "box-no-version")
	if !vNoVer.Blocked() || !slices.Contains(reasonCodes(vNoVer), proto.ReasonChannelNotReady) {
		t.Fatalf("box-no-version verdict = %+v, want blocked with channel_not_ready", vNoVer)
	}

	// 3. Computer with no shell launchers at all + claude_version gets native:claude (synced and unsynced alike).
	for _, mid := range []string{"box-empty-synced", "box-unsynced"} {
		mr := d.Machines[mid]
		if !slices.Contains(mr.Runtimes, "claude") || !slices.Contains(mr.Channels, proto.NativeChannel("claude")) {
			t.Fatalf("%s readiness = %+v, want claude + native:claude", mid, mr)
		}
		v := d.Judge(proto.ExecutionSpec{Runtime: "claude", Channel: proto.NativeChannel("claude")}, mid)
		if v.Level() != proto.CombinationAllowed {
			t.Fatalf("%s native:claude verdict = %+v, want allowed", mid, v)
		}
	}
	// An unsynced computer still reports readiness_unknown (notice, not blocked) for other runtimes.
	vUnsyncedAgy := d.Judge(proto.ExecutionSpec{Runtime: "agy", Channel: proto.NativeChannel("agy")}, "box-unsynced")
	if vUnsyncedAgy.Blocked() || !slices.Contains(reasonCodes(vUnsyncedAgy), proto.ReasonReadinessUnknown) {
		t.Fatalf("box-unsynced agy verdict = %+v, want notice readiness_unknown", vUnsyncedAgy)
	}

	// 4. Computer that already lists plain "claude" does not duplicate runtime, channel, or alias.
	mrListed := d.Machines["box-listed"]
	claudeRuntimes, claudeChannels := 0, 0
	for _, r := range mrListed.Runtimes {
		if r == "claude" {
			claudeRuntimes++
		}
	}
	for _, ch := range mrListed.Channels {
		if ch == proto.NativeChannel("claude") {
			claudeChannels++
		}
	}
	if claudeRuntimes != 1 || claudeChannels != 1 {
		t.Fatalf("box-listed duplicates: runtimes=%v channels=%v", mrListed.Runtimes, mrListed.Channels)
	}
}
