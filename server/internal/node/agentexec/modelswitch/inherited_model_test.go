package modelswitch

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func strPtr(s string) *string { return &s }

func TestInheritedModel(t *testing.T) {
	cases := []struct {
		name               string
		requested          *string
		stateModel         string
		reportedModel      string
		recorded           bool
		preferLiveReported bool
		want               string
	}{
		{
			name:          "gateway echo does not override explicit RequestedModel",
			requested:     strPtr("provider/routed-model"),
			stateModel:    "provider/routed-model",
			reportedModel: "model-snapshot-261118",
			recorded:      true,
			want:          "provider/routed-model",
		},
		{
			name:          "live pick in RequestedModel wins over stale stateModel and gateway echo",
			requested:     strPtr("provider/switched-model"),
			stateModel:    "provider/initial-model",
			reportedModel: "model-snapshot-261118",
			recorded:      true,
			want:          "provider/switched-model",
		},
		{
			name:          "explicit empty RequestedModel keeps launcher default instead of gateway echo or stateModel",
			requested:     strPtr(""),
			stateModel:    "provider/old-model",
			reportedModel: "model-snapshot-261118",
			recorded:      true,
			want:          "",
		},
		{
			name:               "explicit empty RequestedModel wins even when preferLiveReported is true",
			requested:          strPtr(""),
			stateModel:         "claude-opus-4-6",
			reportedModel:      "gemini-4-neon-low",
			recorded:           true,
			preferLiveReported: true,
			want:               "",
		},
		{
			name:          "recorded Persona session with empty stateModel and nil RequestedModel keeps launcher default",
			requested:     nil,
			stateModel:    "",
			reportedModel: "model-snapshot-261118",
			recorded:      true,
			want:          "",
		},
		{
			name:          "recorded Persona session with stateModel and nil RequestedModel prefers stateModel over gateway echo",
			requested:     nil,
			stateModel:    "provider/routed-model",
			reportedModel: "model-snapshot-261118",
			recorded:      true,
			want:          "provider/routed-model",
		},
		{
			name:          "unrecorded external session falls back to reportedModel when stateModel is empty",
			requested:     nil,
			stateModel:    "",
			reportedModel: "claude-sonnet-4-6",
			recorded:      false,
			want:          "claude-sonnet-4-6",
		},
		{
			name:          "unrecorded session with stateModel prefers stateModel over reportedModel",
			requested:     nil,
			stateModel:    "provider/routed-model",
			reportedModel: "model-snapshot-261118",
			recorded:      false,
			want:          "provider/routed-model",
		},
		{
			name:               "live Antigravity switch prefers reportedModel when stateModel is non-orchestrator",
			requested:          nil,
			stateModel:         "claude-opus-4-6",
			reportedModel:      "gemini-4-neon-low",
			recorded:           true,
			preferLiveReported: true,
			want:               "gemini-4-neon-low",
		},
		{
			name:               "Antigravity Orchestrator stateModel is preserved across executor replies",
			requested:          nil,
			stateModel:         "gemini-pro-orchestrator-neon",
			reportedModel:      "gemini-4-neon-low",
			recorded:           true,
			preferLiveReported: true,
			want:               "gemini-pro-orchestrator-neon",
		},
		{
			name:               "preferLiveReported falls back to stateModel when reportedModel is empty",
			requested:          nil,
			stateModel:         "claude-opus-4-6",
			reportedModel:      "",
			recorded:           true,
			preferLiveReported: true,
			want:               "claude-opus-4-6",
		},
		{
			name:          "trims whitespace around RequestedModel",
			requested:     strPtr("  provider/routed-model  "),
			stateModel:    "other",
			reportedModel: "echo",
			recorded:      true,
			want:          "provider/routed-model",
		},
		{
			name:          "default alias in RequestedModel normalizes to empty launcher default",
			requested:     strPtr("default"),
			stateModel:    "provider/old-model",
			reportedModel: "model-snapshot-261118",
			recorded:      true,
			want:          "",
		},
		{
			name:          "inherit[1m] alias in stateModel normalizes to empty launcher default for recorded session",
			requested:     nil,
			stateModel:    "inherit[1m]",
			reportedModel: "model-snapshot-261118",
			recorded:      true,
			want:          "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := InheritedModel(tc.requested, tc.stateModel, tc.reportedModel, tc.recorded, tc.preferLiveReported)
			if got != tc.want {
				t.Fatalf("InheritedModel(%v, %q, %q, recorded=%v, live=%v) = %q, want %q",
					tc.requested, tc.stateModel, tc.reportedModel, tc.recorded, tc.preferLiveReported, got, tc.want)
			}
		})
	}
}

func TestInheritedModelForAgent(t *testing.T) {
	cases := []struct {
		name       string
		agent      string
		sourceKind string
		requested  *string
		state      string
		reported   string
		recorded   bool
		want       string
	}{
		{
			name:       "claude runtime keeps gateway route stateModel over echoed reportedModel",
			agent:      "claude",
			sourceKind: proto.SourceRuntime,
			state:      "provider/routed-model",
			reported:   "model-snapshot-261118",
			recorded:   true,
			want:       "provider/routed-model",
		},
		{
			name:       "codex runtime keeps gateway route stateModel over echoed reportedModel",
			agent:      "codex",
			sourceKind: proto.SourceRuntime,
			state:      "provider/codex-route",
			reported:   "gpt-snapshot-261118",
			recorded:   true,
			want:       "provider/codex-route",
		},
		{
			name:       "non-runtime codex without RequestedModel follows live switched reportedModel",
			agent:      "codex",
			sourceKind: "codex_app_server",
			state:      "gpt-old",
			reported:   "gpt-new",
			recorded:   true,
			want:       "gpt-new",
		},
		{
			name:       "codex terminal with explicit RequestedModel ignores gateway echo",
			agent:      "codex",
			sourceKind: "",
			requested:  strPtr("provider/codex-route"),
			state:      "provider/codex-route",
			reported:   "gpt-snapshot-261118",
			recorded:   true,
			want:       "provider/codex-route",
		},
		{
			name:       "antigravity runtime keeps Orchestrator stateModel over executor reply model",
			agent:      "agy",
			sourceKind: proto.SourceRuntime,
			state:      "gemini-pro-orchestrator-neon",
			reported:   "gemini-4-neon-low",
			recorded:   true,
			want:       "gemini-pro-orchestrator-neon",
		},
		{
			name:       "antigravity runtime follows live switch for non-orchestrator models",
			agent:      "agy",
			sourceKind: proto.SourceRuntime,
			state:      "claude-opus-4-6",
			reported:   "gemini-4-neon-low",
			recorded:   true,
			want:       "gemini-4-neon-low",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := InheritedModelForAgent(tc.agent, tc.sourceKind, tc.requested, tc.state, tc.reported, tc.recorded); got != tc.want {
				t.Fatalf("InheritedModelForAgent(%q, %q, %v, %q, %q, %v) = %q, want %q",
					tc.agent, tc.sourceKind, tc.requested, tc.state, tc.reported, tc.recorded, got, tc.want)
			}
		})
	}
}

func TestInheritedModelEffortAndFingerprint(t *testing.T) {
	same := func(a, b string) bool {
		a = strings.TrimSpace(proto.TrimModelWindow(a))
		b = strings.TrimSpace(proto.TrimModelWindow(b))
		return a != "" && b != "" && strings.EqualFold(a, b)
	}
	cases := []struct {
		name           string
		inheritedModel string
		stateModel     string
		stateEffort    string
		stateFP        string
		wantEffort     string
		wantFP         string
	}{
		{
			name:           "matching model keeps effort and fingerprint",
			inheritedModel: "provider/routed-model",
			stateModel:     "provider/routed-model",
			stateEffort:    "high",
			stateFP:        "fp-1",
			wantEffort:     "high",
			wantFP:         "fp-1",
		},
		{
			name:           "matching model ignoring 1m window and case keeps effort and fingerprint",
			inheritedModel: "Provider/Routed-Model[1m]",
			stateModel:     "provider/routed-model",
			stateEffort:    "high",
			stateFP:        "fp-1",
			wantEffort:     "high",
			wantFP:         "fp-1",
		},
		{
			name:           "switched model drops stale effort and fingerprint",
			inheritedModel: "gpt-new",
			stateModel:     "gpt-old",
			stateEffort:    "ultra",
			stateFP:        "fp-old",
			wantEffort:     "",
			wantFP:         "",
		},
		{
			name:           "switching back to launcher default empty model drops stale effort and fingerprint",
			inheritedModel: "",
			stateModel:     "provider/old-model",
			stateEffort:    "high",
			stateFP:        "fp-old",
			wantEffort:     "",
			wantFP:         "",
		},
		{
			name:           "empty stateModel keeps effort and fingerprint when inherited is also empty",
			inheritedModel: "",
			stateModel:     "",
			stateEffort:    "medium",
			stateFP:        "fp-default",
			wantEffort:     "medium",
			wantFP:         "fp-default",
		},
		{
			name:           "empty stateModel drops fingerprint when inherited names a concrete model",
			inheritedModel: "provider/new-model",
			stateModel:     "",
			stateEffort:    "medium",
			stateFP:        "fp-default",
			wantEffort:     "medium",
			wantFP:         "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := InheritedModelEffort(tc.inheritedModel, tc.stateModel, tc.stateEffort, same); got != tc.wantEffort {
				t.Fatalf("InheritedModelEffort = %q, want %q", got, tc.wantEffort)
			}
			if got := InheritedModelEffort(tc.inheritedModel, tc.stateModel, tc.stateEffort, nil); got != tc.wantEffort {
				t.Fatalf("InheritedModelEffort(default) = %q, want %q", got, tc.wantEffort)
			}
			if got := InheritedModelFingerprint(tc.inheritedModel, tc.stateModel, tc.stateFP, same); got != tc.wantFP {
				t.Fatalf("InheritedModelFingerprint = %q, want %q", got, tc.wantFP)
			}
			if got := InheritedModelFingerprint(tc.inheritedModel, tc.stateModel, tc.stateFP, nil); got != tc.wantFP {
				t.Fatalf("InheritedModelFingerprint(default) = %q, want %q", got, tc.wantFP)
			}
		})
	}
}

func TestRuntimeStartModel(t *testing.T) {
	cases := []struct {
		name        string
		agent       string
		requested   string
		reported    string
		instead     string
		keepDefault bool
		want        string
	}{
		{
			name:      "requested route wins over gateway echo on runtime row",
			agent:     "claude",
			requested: "provider/routed-model",
			reported:  "model-snapshot-261118",
			want:      "provider/routed-model",
		},
		{
			name:        "recorded launcher default stays empty instead of adopting echo",
			agent:       "claude",
			requested:   "",
			reported:    "model-snapshot-261118",
			keepDefault: true,
			want:        "",
		},
		{
			name:        "explicit default alias keeps launcher default via KeepRuntimeDefaultModel",
			agent:       "claude",
			requested:   "default",
			reported:    "model-snapshot-261118",
			keepDefault: KeepRuntimeDefaultModel("claude", true, "default"),
			want:        "",
		},
		{
			name:        "explicit inherit[1m] alias keeps launcher default via KeepRuntimeDefaultModel",
			agent:       "pi",
			requested:   "inherit[1m]",
			reported:    "model-snapshot-261118",
			keepDefault: KeepRuntimeDefaultModel("pi", true, "inherit[1m]"),
			want:        "",
		},
		{
			name:      "cursor ACP preserves canonical reported model over folded base request",
			agent:     "cursor",
			requested: "gemini-4-neon",
			reported:  "gemini-4-neon-high",
			want:      "gemini-4-neon-high",
		},
		{
			name:        "cursor ACP default start keeps reported real default model",
			agent:       "cursor",
			requested:   "default",
			reported:    "auto-smart",
			keepDefault: KeepRuntimeDefaultModel("cursor", true, "default"),
			want:        "auto-smart",
		},
		{
			name:      "rejected model via instead.Model is not persisted (falls back to accepted reported model)",
			agent:     "claude",
			requested: "gpt-rejected",
			reported:  "provider/default-model",
			instead:   "gpt-rejected",
			want:      "provider/default-model",
		},
		{
			name:        "rejected model via instead.Model with keepDefault clears to provider default",
			agent:       "claude",
			requested:   "gpt-rejected",
			reported:    "model-snapshot-261118",
			instead:     "gpt-rejected",
			keepDefault: true,
			want:        "",
		},
		{
			name:      "unspecified start falls back to runtime reported model",
			agent:     "agy",
			requested: "",
			reported:  "gemini-4-neon-low",
			want:      "gemini-4-neon-low",
		},
		{
			name:      "whitespace is trimmed",
			agent:     "agy",
			requested: "  ",
			reported:  "  claude-opus-4-6  ",
			want:      "claude-opus-4-6",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := RuntimeStartModel(tc.agent, tc.requested, tc.reported, tc.instead, tc.keepDefault); got != tc.want {
				t.Fatalf("RuntimeStartModel(%q, %q, %q, %q, %v) = %q, want %q",
					tc.agent, tc.requested, tc.reported, tc.instead, tc.keepDefault, got, tc.want)
			}
		})
	}
}

func TestRuntimeModelChange(t *testing.T) {
	cases := []struct {
		name                                      string
		agent                                     string
		curM, curE, curFP, reqM, reqE, repM, repE string
		wantM, wantE, wantFP                      string
		wantChanged                               bool
	}{
		{
			name:  "requested route wins over gateway echo and clears stale effort and fingerprint on switch",
			agent: "pi",
			curM:  "provider/model-a", curE: "high", curFP: "fp-a",
			reqM: "provider/model-b", repM: "model-b-snapshot-261118",
			wantM: "provider/model-b", wantE: "", wantFP: "", wantChanged: true,
		},
		{
			name:  "requested switch with empty response payload still records requested model",
			agent: "pi",
			curM:  "provider/model-a", curE: "high", curFP: "fp-a",
			reqM: "provider/model-b", reqE: "medium",
			wantM: "provider/model-b", wantE: "medium", wantFP: "", wantChanged: true,
		},
		{
			name:  "switch back to default alias clears model, stale effort, and fingerprint",
			agent: "pi",
			curM:  "provider/model-a", curE: "high", curFP: "fp-a",
			reqM: "default", repM: "model-snapshot-261118",
			wantM: "", wantE: "", wantFP: "", wantChanged: true,
		},
		{
			name:  "effort-only change keeps current model and fingerprint",
			agent: "pi",
			curM:  "provider/model-a", curE: "low", curFP: "fp-a",
			reqE: "high", repE: "high",
			wantM: "provider/model-a", wantE: "high", wantFP: "fp-a", wantChanged: true,
		},
		{
			name:  "no-op switch reports unchanged",
			agent: "pi",
			curM:  "provider/model-a", curE: "high", curFP: "fp-a",
			reqM: "provider/model-a", reqE: "high",
			wantM: "provider/model-a", wantE: "high", wantFP: "fp-a", wantChanged: false,
		},
		{
			name:  "cursor ACP canonical model readback wins over folded base request",
			agent: "cursor",
			curM:  "gemini-4-neon-high", curE: "high", curFP: "fp-cur",
			reqM: "gemini-4-neon", repM: "gemini-4-neon-medium", repE: "medium",
			wantM: "gemini-4-neon-medium", wantE: "medium", wantFP: "", wantChanged: true,
		},
		{
			name:  "cursor ACP model-only readback clears effort when bridge returns empty effort",
			agent: "cursor",
			curM:  "gemini-4-neon-high", curE: "high", curFP: "fp-cur",
			reqM: "auto-smart", repM: "auto-smart", repE: "",
			wantM: "auto-smart", wantE: "", wantFP: "", wantChanged: true,
		},
		{
			name:  "cursor ACP effort-only switch updates canonical model and effort",
			agent: "cursor",
			curM:  "gemini-4-neon-high", curE: "high", curFP: "",
			reqE: "low", repM: "gemini-4-neon-low", repE: "low",
			wantM: "gemini-4-neon-low", wantE: "low", wantFP: "", wantChanged: true,
		},
		{
			name:  "cursor ACP unapplied model=default keeps current model, effort, and fingerprint",
			agent: "cursor",
			curM:  "gemini-4-neon-high", curE: "high", curFP: "fp-cur",
			reqM: "default", repM: "gemini-4-neon-high", repE: "high",
			wantM: "gemini-4-neon-high", wantE: "high", wantFP: "fp-cur", wantChanged: false,
		},
		{
			name:  "cursor ACP model=default with new effort records bridge's updated canonical model and effort",
			agent: "cursor",
			curM:  "gemini-4-neon-high", curE: "high", curFP: "fp-cur",
			reqM: "default", reqE: "low", repM: "gemini-4-neon-low", repE: "low",
			wantM: "gemini-4-neon-low", wantE: "low", wantFP: "", wantChanged: true,
		},
		{
			name:  "cursor ACP model=default with empty reply does not clear current model",
			agent: "cursor",
			curM:  "gemini-4-neon-high", curE: "high", curFP: "fp-cur",
			reqM:  "default",
			wantM: "gemini-4-neon-high", wantE: "high", wantFP: "fp-cur", wantChanged: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotM, gotE, gotFP, changed := record.RuntimeModelPatch(tc.curM, tc.curE, tc.curFP, RuntimeModelChange(tc.agent, tc.reqM, tc.reqE, tc.repM, tc.repE))
			if gotM != tc.wantM || gotE != tc.wantE || gotFP != tc.wantFP || changed != tc.wantChanged {
				t.Fatalf("RuntimeModelPatch = (%q, %q, %q, %v), want (%q, %q, %q, %v)",
					gotM, gotE, gotFP, changed, tc.wantM, tc.wantE, tc.wantFP, tc.wantChanged)
			}
		})
	}
}

func TestInheritedModelProperties(t *testing.T) {
	modelGen := rapid.SampledFrom([]string{
		"",
		"  ",
		"default",
		"inherit[1m]",
		"opus",
		"OPUS[1m]",
		"provider/routed-model",
		"provider/routed-model[1m]",
		"model-snapshot-261118",
		"gemini-4-neon-low",
		"gemini-pro-orchestrator-neon",
	})
	agentGen := rapid.SampledFrom([]string{"", "claude", "codex", "agy", "pi", "cursor", "traex"})
	sourceGen := rapid.SampledFrom([]string{"", proto.SourceRuntime, "codex_app_server", "herdr"})
	effortGen := rapid.SampledFrom([]string{"", "low", "medium", "high", "max", "ultra"})
	fpGen := rapid.SampledFrom([]string{"", "fp-a"})

	rapid.Check(t, func(t *rapid.T) {
		hasReq := rapid.Bool().Draw(t, "hasReq")
		reqVal := modelGen.Draw(t, "reqVal")
		var req *string
		if hasReq {
			req = &reqVal
		}
		agent := agentGen.Draw(t, "agent")
		sourceKind := sourceGen.Draw(t, "sourceKind")
		stateModel := modelGen.Draw(t, "stateModel")
		reportedModel := modelGen.Draw(t, "reportedModel")
		recorded := rapid.Bool().Draw(t, "recorded")
		stateEffort := effortGen.Draw(t, "stateEffort")
		stateFP := fpGen.Draw(t, "stateFP")

		preferLive := PreferLiveReportedModel(agent, sourceKind)
		got := InheritedModelForAgent(agent, sourceKind, req, stateModel, reportedModel, recorded)

		// Invariant 1: non-nil RequestedModel is always authoritative (normalizing default/inherit to ""),
		// regardless of agent, sourceKind, reportedModel, stateModel, or recorded flag.
		if req != nil {
			want := cleanInheritedModel(*req)
			if got != want {
				t.Fatalf("non-nil RequestedModel=%q overridden: got %q (agent=%q source=%q state=%q reported=%q)",
					*req, got, agent, sourceKind, stateModel, reportedModel)
			}
		}

		// Invariant 2: for a recorded session whose agent/source does not prefer live reported models (e.g. Claude,
		// Codex runtime, pi, cursor, traex), reportedModel never leaks when RequestedModel is nil.
		if req == nil && recorded && !preferLive {
			if got != cleanInheritedModel(stateModel) {
				t.Fatalf("recorded session leaked reportedModel=%q: got %q, want stateModel=%q",
					reportedModel, got, cleanInheritedModel(stateModel))
			}
		}

		// Invariant 3: an Antigravity Orchestrator recorded in stateModel is never overwritten by a live executor
		// reportedModel when RequestedModel is nil.
		if req == nil && preferLive && proto.IsOrchestratorModelID(cleanInheritedModel(stateModel)) {
			if got != cleanInheritedModel(stateModel) {
				t.Fatalf("Orchestrator stateModel=%q overridden by reported=%q -> %q",
					stateModel, reportedModel, got)
			}
		}

		// Invariant 4: result is always whitespace-trimmed, never a default placeholder, and idempotent.
		if got != strings.TrimSpace(got) || isDefaultAlias(got) {
			t.Fatalf("result not normalized: %q", got)
		}
		if again := InheritedModelForAgent(agent, sourceKind, &got, stateModel, reportedModel, recorded); again != got {
			t.Fatalf("idempotence violated: first=%q second=%q", got, again)
		}

		// Invariant 5: InheritedModelEffort and InheritedModelFingerprint drop stale metadata whenever the model changes.
		eff := InheritedModelEffort(got, stateModel, stateEffort, nil)
		if eff != "" && eff != stateEffort {
			t.Fatalf("unexpected effort mutation: got %q, stateEffort=%q", eff, stateEffort)
		}
		if strings.TrimSpace(stateModel) != "" && (got == "" || !record.SameLaunchModel(got, stateModel)) {
			if eff != "" {
				t.Fatalf("stale effort leaked: inherited=%q stateModel=%q stateEffort=%q got=%q",
					got, stateModel, stateEffort, eff)
			}
			if fp := InheritedModelFingerprint(got, stateModel, stateFP, nil); fp != "" {
				t.Fatalf("stale fingerprint leaked: inherited=%q stateModel=%q stateFP=%q got=%q",
					got, stateModel, stateFP, fp)
			}
		}
		if strings.TrimSpace(stateModel) != "" && got != "" && record.SameLaunchModel(got, stateModel) {
			if eff != stateEffort {
				t.Fatalf("matching model effort dropped: inherited=%q stateModel=%q stateEffort=%q got=%q",
					got, stateModel, stateEffort, eff)
			}
			if fp := InheritedModelFingerprint(got, stateModel, stateFP, nil); fp != stateFP {
				t.Fatalf("matching model fingerprint dropped: inherited=%q stateModel=%q stateFP=%q got=%q",
					got, stateModel, stateFP, fp)
			}
		}

		// Invariant 6: RuntimeStartModel respects insteadModel rejection, preserves canonical readbacks on Cursor ACP,
		// preserves non-empty requested models on non-canonical runtimes, and preserves explicit launcher defaults
		// (including "default"/"inherit" aliases) when KeepRuntimeDefaultModel is true.
		insteadModel := modelGen.Draw(t, "insteadModel")
		keepDefault := KeepRuntimeDefaultModel(agent, recorded, got)
		rs := RuntimeStartModel(agent, got, reportedModel, insteadModel, keepDefault)
		if strings.TrimSpace(insteadModel) == "" && !preferCanonicalRuntimeModel(agent) && got != "" && rs != got {
			t.Fatalf("RuntimeStartModel overrode requested=%q with reported=%q (agent=%q) -> %q", got, reportedModel, agent, rs)
		}
		if strings.TrimSpace(insteadModel) == "" && got == "" && keepDefault && rs != "" {
			t.Fatalf("RuntimeStartModel leaked reported=%q when keepDefault=true (agent=%q) -> %q", reportedModel, agent, rs)
		}
		if strings.TrimSpace(insteadModel) != "" && rs == got && got != "" && got != cleanInheritedModel(reportedModel) {
			t.Fatalf("RuntimeStartModel persisted rejected model %q despite instead=%q", got, insteadModel)
		}
		if KeepRuntimeDefaultModel(agent, true, "default") != KeepRuntimeDefaultModel(agent, true, "") {
			t.Fatalf("KeepRuntimeDefaultModel disagreed between empty string and default alias for agent=%q", agent)
		}

		// Invariant 7: Cursor ACP RuntimeModelPatch never clears currentModel on an unapplied model="default"
		// request and always records the bridge's confirmed (repModel, repEffort) readback when present.
		if preferCanonicalRuntimeModel(agent) {
			repE := effortGen.Draw(t, "cursorRepEffort")
			reqE := effortGen.Draw(t, "cursorReqEffort")
			curM := cleanInheritedModel(stateModel)
			repM := cleanInheritedModel(reportedModel)
			gotM, gotE, _, _ := record.RuntimeModelPatch(curM, stateEffort, stateFP, RuntimeModelChange(agent, "default", reqE, repM, repE))
			if repM != "" && gotM != repM {
				t.Fatalf("cursor model=default ignored bridge reportedModel=%q: got %q", repM, gotM)
			}
			if repM == "" && curM != "" && gotM != curM {
				t.Fatalf("cursor model=default cleared currentModel=%q without bridge change: got %q", curM, gotM)
			}
			if (repM != "" || repE != "") && gotE != repE {
				t.Fatalf("cursor model=default ignored bridge reportedEffort=%q: got %q", repE, gotE)
			}
		}
	})
}
