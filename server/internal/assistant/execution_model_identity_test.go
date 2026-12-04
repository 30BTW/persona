//go:build !assistant_shard || assistant_task

package assistant

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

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
	putLaunchers(t, s, storedLauncher{ManagedLauncher: launcher})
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
				p, ok := s.modelPickOf(ctx, "server", "main")
				if saved := p.wire(); !ok || got.ModelPick != want || saved == nil || *saved != want {
					t.Fatalf("response %+v, saved %+v, want %+v", got.ModelPick, p, want)
				}
				if tc.want == "" {
					continue // following the configured default sends no explicit model in the pick
				}
				params := map[string]any{}
				err = s.applyPick(ctx, params, p)
				turn, ok := params["exec"].(proto.ExecTurn)
				if err != nil || !ok || params["model"] != tc.want || turn.Spec.Model != tc.want || turn.WireModel != tc.want {
					t.Fatalf("turn for %+v: %+v, %v", p, params, err)
				}
			}
		})
	}
}

func TestClaudeTierAliasEvidenceIsScopedToTheMachineAndLauncher(t *testing.T) {
	s, f := pickFixture(t)
	ctx := t.Context()
	f.devices = []Device{
		{ID: "server", Online: true, ClaudeVersion: "2.1.0"},
		{ID: "other", Online: true, ClaudeVersion: "2.1.0"},
	}
	const newer, older = "claude-opus-5-5", "claude-opus-4-6"
	models := []proto.ProviderModel{{ID: newer}, {ID: older}}
	putLaunchers(t, s,
		storedLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw", Models: models}},
		storedLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "relay", Models: models}},
		storedLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "bare", Models: models, OpusModel: newer, DisableOneMillionSuffix: true}},
	)
	cache := func(machine, launcher, model string) {
		s.cacheLauncherModelRows(ctx, machine, launcher, []proto.AgentModel{{ID: model, Aliases: []string{"opus"}}})
	}
	cache("server", "gw", newer)
	cache("other", "gw", older)
	cache("server", "relay", older)
	cache("server", "claude", newer)
	cache("other", "claude", older)

	for _, tc := range []struct{ machine, channel, id, want string }{
		{"server", "gw", "opus", newer}, {"other", "gw", "opus", older},
		{"server", "relay", "opus", older}, {"other", "relay", "opus", ""},
		{"server", "native:claude", "opus", newer}, {"other", "native:claude", "opus", older},
		{"server", "bare", "opus[1m]", newer},
	} {
		v := s.execDecl(ctx).judge(proto.ExecutionSpec{Runtime: "claude", Channel: tc.channel, Model: tc.id}, tc.machine)
		if tc.want == "" {
			if !v.blocked() || v.reasons[0].code != proto.ReasonModelNotOffered {
				t.Fatalf("unmapped %+v resolved as %+v", tc, v)
			}
		} else if v.blocked() || v.spec.Model != tc.want || v.wireModel != tc.want {
			t.Fatalf("%+v resolved as %+v", tc, v)
		}
	}
	old := modelPick{MachineID: "other", Launcher: "gw", Runtime: "claude", Channel: "gw", Model: "opus"}
	params := map[string]any{}
	if got := s.withExecTurn(ctx, params, old); got.Model != older {
		t.Fatalf("old saved pick: %+v with %+v", got, params)
	}

	cache("server", "bare", older) // disagrees with the configured tier
	s.cacheLauncherModelRows(ctx, "server", "relay", []proto.AgentModel{{ID: "opus", Resolved: newer}, {ID: "opus", Resolved: older}})
	for _, channel := range []string{"bare", "relay"} {
		d := s.execDecl(ctx)
		for _, pick := range []proto.ExecutionSpec{{Model: "opus"}, {Runtime: "claude", Channel: channel, Model: "opus"}} {
			if _, err := d.projectSpec(channel, pick, "server"); err == nil {
				t.Fatalf("accepted conflicting mapping on %s for %+v", channel, pick)
			}
		}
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
			putLaunchers(t, s, storedLauncher{ManagedLauncher: l})
			s.models.ownMu.Lock()
			s.models.own = map[string]ownSeen{"server/claude": {st: own, at: time.Now()}}
			s.models.ownMu.Unlock()
			d := s.execDeclFor(ctx, "assistant")
			recommended := func(machine string) bool {
				return slices.ContainsFunc(d.verdicts(machine, i18n.Lang("en")), func(v proto.CombinationVerdict) bool {
					return v.Spec.Channel == "gw" && v.Recommended
				})
			}
			blocked := setting == proto.OwnServiceSkip && own.Known && own.Own
			if recommended("server") == blocked || !recommended("other") {
				t.Fatalf("own service %q, %+v: server %+v, other %+v", setting, own, d.machines["server"], d.machines["other"])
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
