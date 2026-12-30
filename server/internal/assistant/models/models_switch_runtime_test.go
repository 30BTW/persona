package models

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

const switchRuntimeProviderID = "launcher.fixture-runtime"

func fixtureSwitchRuntime() proto.Launcher {
	return proto.Launcher{Name: "fixture-runtime", Agent: "dsh", Source: "dsh", Assistant: true,
		DisplayName: "Fixture runtime", Model: "Not a model ID"}
}

func fixtureSwitchRuntimeModelRPC(machine string, raw json.RawMessage) (any, error) {
	var params struct {
		Name    string `json:"name"`
		Purpose string `json:"purpose"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, err
	}
	if machine != "server" || params.Name != "fixture-runtime" {
		return nil, fmt.Errorf("unexpected catalog target: %s / %+v", machine, params)
	}
	return proto.LauncherModels{Agent: "dsh", Models: []proto.AgentModel{{ID: "exact-model", Name: "Exact model", Default: true,
		EffortOptions: []proto.ModelEffortOption{{ID: "medium"}, {ID: "high"}}, DefaultEffort: "medium"}}}, nil
}

func TestSwitchRuntimeSourceQueryIsLazyExactAndOwnerOnly(t *testing.T) {
	c, h, st := newInheritanceTestHost(t)
	h.zshrc["server"] = []proto.Launcher{fixtureSwitchRuntime()}
	other := fixtureSwitchRuntime()
	other.Name = "other-only-runtime"
	h.zshrc["inbox"] = []proto.Launcher{other}
	putInheritanceSetting(t, st, LaunchersZshrcKey, h.zshrc)
	h.answerNode(assistantwire.DeviceLaunchersModels, fixtureSwitchRuntimeModelRPC)
	read := func(role, ext, query string, wantStatus int) []assistantwire.ModelSwitchSource {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, assistantwire.ModelSwitchSourcesPath+query, nil)
		for _, value := range strings.Split(role, ",") {
			r.Header.Add(assistantwire.RoleHeader, value)
		}
		if ext != "" {
			r.Header.Set(assistantwire.ExtensionHeader, ext)
		}
		c.serveSwitchSources(w, r)
		if w.Code != wantStatus {
			t.Fatalf("GET %s = %d, want %d: %s", query, w.Code, wantStatus, w.Body)
		}
		if wantStatus != http.StatusOK {
			return nil
		}
		var out assistantwire.ModelSwitchSources
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Sources
	}
	byProvider := func(rows []assistantwire.ModelSwitchSource, provider string) *assistantwire.ModelSwitchSource {
		for _, row := range rows {
			if row.Provider == provider {
				return &row
			}
		}
		return nil
	}
	if byProvider(read("full", "", "", http.StatusOK), switchRuntimeProviderID) != nil {
		t.Fatal("legacy inventory exposed a runtime-only source without opt-in")
	}
	rows := read("full", "", "?runtime_sources=1", http.StatusOK)
	metadata := byProvider(rows, switchRuntimeProviderID)
	if metadata == nil || !metadata.SingleSourceOnly || !slices.Equal(metadata.Machines, []string{"server"}) ||
		len(metadata.Models) != 0 || metadata.DefaultModel != "" || byProvider(rows, "launcher.other-only-runtime") != nil ||
		byProvider(rows, "launcher.screening") == nil || byProvider(rows, "launcher.screening").SingleSourceOnly {
		t.Fatalf("wrong lazy runtime or legacy sources: %+v", rows)
	}
	h.mu.Lock()
	calls := slices.Clone(h.calls)
	h.mu.Unlock()
	if slices.ContainsFunc(calls, func(call assistantwire.DeviceCall) bool { return call.Method == assistantwire.DeviceLaunchersModels }) {
		t.Fatalf("base inventory fetched model catalog: %+v", calls)
	}
	read("full", "fake-extension", "?provider="+switchRuntimeProviderID, http.StatusNotFound)
	read("full", "fake-extension", "?runtime_sources=1&provider="+switchRuntimeProviderID, http.StatusNotFound)
	read("full,extension", "", "?runtime_sources=1&provider="+switchRuntimeProviderID, http.StatusNotFound)
	read("full", "", "?runtime_sources=1&provider=launcher.other-only-runtime&machine=inbox", http.StatusNotFound)
	rows = read("full", "", "?runtime_sources=1&provider="+switchRuntimeProviderID, http.StatusOK)
	if len(rows) != 1 || rows[0].Provider != switchRuntimeProviderID || rows[0].DefaultModel != "exact-model" ||
		len(rows[0].Models) != 1 || rows[0].Models[0].ID != "exact-model" || rows[0].Models[0].DefaultEffort != "medium" ||
		!slices.Equal(rows[0].Models[0].Efforts, []string{"medium", "high"}) {
		t.Fatalf("not the selected machine's advertised models and efforts: %+v", rows)
	}
}

func TestSwitchRuntimeCatalogDoesNotInferModelOrEffort(t *testing.T) {
	p := switchRuntimeCatalog(ModelProvider{}, proto.LauncherModels{EffortRule: proto.EffortRuleAny,
		LocalDefault: &proto.LocalCLIDefault{Model: "ignored-default"}, Models: []proto.AgentModel{
			{ID: "fixed", Default: true, NoEffort: true, DefaultEffort: "medium", Efforts: []string{"medium"}},
			{ID: "unknown-efforts"}, {ID: "custom", Custom: true},
		}})
	if p.Model != "fixed" || len(p.Models) != 2 || !switchRuntimeBindingOffered(p, "", "") ||
		!switchRuntimeBindingOffered(p, "unknown-efforts", "") || switchRuntimeBindingOffered(p, "", "medium") ||
		switchRuntimeBindingOffered(p, "unknown-efforts", "medium") || switchRuntimeBindingOffered(p, "custom", "") {
		t.Fatalf("catalog inferred an unadvertised model or effort: %+v", p)
	}
}

func TestSwitchRuntimePreviewApplyBackgroundAndRetainedInheritor(t *testing.T) {
	for _, retained := range []bool{false, true} {
		t.Run(fmt.Sprintf("retained_guest=%t", retained), func(t *testing.T) {
			r := newOverrideRig(t)
			list := []proto.Launcher{{Name: "claude", Source: "builtin", Agent: "claude"}, fixtureSwitchRuntime()}
			r.launchers("server", list...)
			r.put(LaunchersZshrcKey, map[string][]proto.Launcher{"server": list})
			r.h.answerNode(assistantwire.DeviceLaunchersModels, fixtureSwitchRuntimeModelRPC)
			r.h.answerNode(assistantwire.DeviceLaunchersModelCheck, func(_ string, raw json.RawMessage) (any, error) {
				var req struct {
					Name string `json:"name"`
				}
				if err := json.Unmarshal(raw, &req); err != nil {
					return nil, err
				}
				agent := launcherAgent(req.Name)
				if req.Name == fixtureSwitchRuntime().Name {
					agent = "dsh"
				}
				return map[string]string{"agent": agent}, nil
			})
			for _, id := range []string{"assistant", "agent.new", PurposeAgent, kb.PurposeMeetingRoom, "kb"} {
				r.binding(id, assistantwire.ModelBinding{Provider: "launcher.claude", Model: "before"})
			}
			if !retained {
				r.binding(PurposeLarkxGuest, assistantwire.ModelBinding{Provider: "launcher.claude", Model: "guest-before"})
			}
			beforeAssistant, beforeAgent, beforeKb := r.row("assistant"), r.row("agent.new"), r.row("kb")
			req := assistantwire.ModelSwitchAllRequest{Provider: switchRuntimeProviderID, Model: "exact-model", DryRun: true, ExpectedRevision: r.catalog().OverridesRevision}
			result := r.switchResult(r.switchAll(req))
			if _, ok := switchChange(result, assistantwire.ModelSwitchTargetKindDefault, "agent.new"); !ok {
				t.Fatalf("eligible new Agent default not planned: %+v", result)
			}
			if _, ok := switchChange(result, assistantwire.ModelSwitchTargetKindDefault, "assistant"); ok == retained {
				t.Fatalf("Assistant default change should be blocked only by retained guest: %+v", result)
			}
			if skip, ok := switchSkip(result, assistantwire.ModelSwitchTargetKindDefault, "kb"); !ok || skip.Code != assistantwire.ModelSwitchSkipCodeBackgroundKept {
				t.Fatalf("background default should be kept without opt-in: %+v", result.Skipped)
			}
			req.IncludeBackground = true
			result = r.switchResult(r.switchAll(req))
			if skip, ok := switchSkip(result, assistantwire.ModelSwitchTargetKindDefault, "kb"); !ok ||
				skip.Reason != "This runtime does not support isolated background model calls on the computer that runs this use." {
				t.Fatalf("opt-in must not grant model.run: %+v", result.Skipped)
			}
			if result.Applied || result.UndoReceipt != "" || !reflect.DeepEqual(r.row("assistant"), beforeAssistant) || !reflect.DeepEqual(r.row("agent.new"), beforeAgent) || !reflect.DeepEqual(r.row("kb"), beforeKb) {
				t.Fatalf("preview wrote a default: %+v", result)
			}
			req.DryRun = false
			req.RuntimePreview = result.RuntimePreview
			out := r.switchResult(r.switchAll(req))
			if !out.Applied || r.row("agent.new").record.Binding.Provider != switchRuntimeProviderID || r.row("kb").record.Binding.Provider != "launcher.claude" {
				t.Fatalf("unexpected apply: %+v", out)
			}
			requireOverrideStatus(t, r.restore(out.UndoReceipt), http.StatusOK, "")
			if a, n, b := r.row("assistant"), r.row("agent.new"), r.row("kb"); a.record.Binding != beforeAssistant.record.Binding ||
				n.record.Binding != beforeAgent.record.Binding || !reflect.DeepEqual(b, beforeKb) || n.revision != beforeAgent.revision+2 {
				t.Fatalf("undo did not restore changed defaults and leave kb alone: assistant=%+v agent=%+v kb=%+v", a, n, b)
			}
		})
	}
}

func TestSwitchRuntimeDisconnectAndBalancedAreNotApplied(t *testing.T) {
	r := newOverrideRig(t)
	r.launchers("server", fixtureSwitchRuntime())
	r.h.answerNode(assistantwire.DeviceLaunchersModels, fixtureSwitchRuntimeModelRPC)
	r.binding("assistant", assistantwire.ModelBinding{Provider: "launcher.claude", Model: "before"})
	req := assistantwire.ModelSwitchAllRequest{Provider: switchRuntimeProviderID, Model: "exact-model", DryRun: true, ExpectedRevision: r.catalog().OverridesRevision}
	mixed := req
	mixed.Sources = []assistantwire.ModelSwitchSourceTarget{{Provider: switchRuntimeProviderID}, {Provider: "launcher.claude"}}
	requireOverrideStatus(t, r.switchAll(mixed), http.StatusUnprocessableEntity, "")
	preview := r.switchResult(r.switchAll(req))
	req.RuntimePreview = preview.RuntimePreview
	r.h.mu.Lock()
	r.h.devices[0].Online = false
	r.h.mu.Unlock()
	req.DryRun = false
	w := r.switchAll(req)
	if w.Code != http.StatusConflict {
		t.Fatalf("disconnected apply = %d: %s", w.Code, w.Body)
	}
	if got := r.row("assistant").record.Binding.Provider; got != "launcher.claude" {
		t.Fatalf("disconnected runtime wrote the Assistant default: %s", got)
	}
}

func TestSwitchRuntimeApplyRejectsUnpreviewedOrChangedPlan(t *testing.T) {
	r := newOverrideRig(t)
	r.launchers("server", fixtureSwitchRuntime())
	r.binding("assistant", assistantwire.ModelBinding{Provider: "launcher.claude", Model: "before"})
	r.binding("agent.new", assistantwire.ModelBinding{Provider: "launcher.claude", Model: "before"})
	phase := "assistant-only"
	r.h.answerNode(assistantwire.DeviceLaunchersModels, func(machine string, raw json.RawMessage) (any, error) {
		var params struct {
			Purpose string `json:"purpose"`
		}
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, err
		}
		if phase == "assistant-only" && params.Purpose == "" {
			return proto.LauncherModels{Agent: "dsh"}, nil
		}
		return fixtureSwitchRuntimeModelRPC(machine, raw)
	})
	beforeAssistant, beforeAgent := r.row("assistant"), r.row("agent.new")
	req := assistantwire.ModelSwitchAllRequest{Provider: switchRuntimeProviderID, Model: "exact-model", DryRun: true, ExpectedRevision: r.catalog().OverridesRevision}
	preview := r.switchResult(r.switchAll(req))
	if preview.RuntimePreview == "" {
		t.Fatal("runtime preview lacked its plan token")
	}
	if _, planned := switchChange(preview, assistantwire.ModelSwitchTargetKindDefault, "agent.new"); planned {
		t.Fatalf("preview included new Agents without a matching model: %+v", preview)
	}
	req.DryRun = false
	requireOverrideStatus(t, r.switchAll(req), http.StatusConflict, "")
	req.RuntimePreview = preview.RuntimePreview
	phase = "assistant-and-agent"
	requireOverrideStatus(t, r.switchAll(req), http.StatusConflict, "")
	if !reflect.DeepEqual(r.row("assistant"), beforeAssistant) || !reflect.DeepEqual(r.row("agent.new"), beforeAgent) || r.catalog().OverridesRevision != req.ExpectedRevision {
		t.Fatal("applying an unpreviewed or changed runtime plan wrote model settings")
	}
}

func TestSwitchRuntimeNewAgentUsesStartHostPermissionModes(t *testing.T) {
	for _, allow := range []bool{true, false} {
		t.Run(fmt.Sprintf("start_host_allows_plan=%t", allow), func(t *testing.T) {
			r := newOverrideRig(t)
			r.h.mu.Lock()
			r.h.devices[0].Engine = proto.EnginePaseo
			r.h.mu.Unlock()
			native, start := fixtureSwitchRuntime(), fixtureSwitchRuntime()
			native.PermissionModes = proto.PermissionModeSetOf(proto.ModePlan)
			start.PermissionModes = proto.PermissionModeSetOf("default")
			if allow {
				native.PermissionModes, start.PermissionModes = start.PermissionModes, native.PermissionModes
			}
			nativeList := []proto.Launcher{{Name: "claude", Source: "builtin", Agent: "claude"}, native}
			r.launchers("server", nativeList...)
			r.h.answerNode(assistantwire.DeviceLaunchersList, func(machine string, raw json.RawMessage) (any, error) {
				var params struct {
					Host string `json:"host"`
				}
				if err := json.Unmarshal(raw, &params); err != nil {
					return nil, err
				}
				if machine == "server" && params.Host == proto.EnginePaseo {
					return map[string]any{"launchers": []proto.Launcher{start}, "host_runtime": true}, nil
				}
				if machine == "server" {
					return map[string]any{"launchers": nativeList}, nil
				}
				return map[string]any{"launchers": []proto.Launcher{{Name: "claude", Source: "builtin", Agent: "claude"}}}, nil
			})
			r.h.answerNode(assistantwire.DeviceLaunchersModels, fixtureSwitchRuntimeModelRPC)
			r.binding("agent.new", assistantwire.ModelBinding{Provider: "launcher.claude", PermissionMode: proto.ModePlan})
			// Keep the AI twin on its own supported launcher so this fixture tests the Agent host's
			// permission modes, not the intentionally separate retained-inheritor guard.
			r.binding(PurposeAgent, assistantwire.ModelBinding{Provider: "launcher.claude", Model: "inbox-before"})
			req := assistantwire.ModelSwitchAllRequest{Provider: switchRuntimeProviderID, Model: "exact-model", DryRun: true, ExpectedRevision: r.catalog().OverridesRevision}
			preview := r.switchResult(r.switchAll(req))
			change, planned := switchChange(preview, assistantwire.ModelSwitchTargetKindDefault, "agent.new")
			if planned != allow || planned && (change.After.Provider != switchRuntimeProviderID || change.After.Model != req.Model) {
				t.Fatalf("Agent switch must check start-host permission, not native permission: %+v", preview)
			}
			if !allow {
				skip, ok := switchSkip(preview, assistantwire.ModelSwitchTargetKindDefault, "agent.new")
				if !ok || skip.Code != assistantwire.ModelSwitchSkipCodeIncompatible {
					t.Fatalf("Agent switch must report the ineligible start-host permission: %+v", preview.Skipped)
				}
			}
		})
	}
}

func TestSwitchRuntimeDoesNotChangeExistingConversationPicks(t *testing.T) {
	r := newOverrideRig(t)
	r.launchers("server", fixtureSwitchRuntime())
	r.h.answerNode(assistantwire.DeviceLaunchersModels, fixtureSwitchRuntimeModelRPC)
	picks := map[string]ModelPick{"session-1": {MachineID: "server", Launcher: "claude", Model: "claude-mine", At: time.Unix(10, 0).UTC()}}
	r.put(ModelPicksKey, picks)
	r.binding("agent.new", assistantwire.ModelBinding{Provider: "launcher.claude", Model: "before"})
	// Make the Agent default eligible for a real write. An inheriting Inbox twin
	// must otherwise protect that root, independent of the conversation-pick guard.
	r.binding(PurposeAgent, assistantwire.ModelBinding{Provider: "launcher.claude", Model: "inbox-before"})
	req := assistantwire.ModelSwitchAllRequest{Provider: switchRuntimeProviderID, Model: "exact-model", DryRun: true, ExpectedRevision: r.catalog().OverridesRevision}
	preview := r.switchResult(r.switchAll(req))
	req.FollowDefaults = true
	requireOverrideStatus(t, r.switchAll(req), http.StatusUnprocessableEntity, "connection_incompatible")
	req.DryRun, req.RuntimePreview = false, preview.RuntimePreview
	requireOverrideStatus(t, r.switchAll(req), http.StatusUnprocessableEntity, "connection_incompatible")
	req.FollowDefaults = false
	apply := r.switchResult(r.switchAll(req))
	if !apply.Applied || len(preview.Conversations) != 0 || len(apply.Conversations) != 0 {
		t.Fatalf("switch must only change defaults: preview %+v; applied %+v", preview, apply)
	}
	var stored map[string]ModelPick
	if _, err := r.db.Setting(t.Context(), ModelPicksKey, &stored); err != nil || !reflect.DeepEqual(stored, picks) || r.c.FollowsDefaults(t.Context(), "server", "session-1") {
		t.Fatalf("switch changed existing conversation picks: %+v, %v", stored, err)
	}
}
