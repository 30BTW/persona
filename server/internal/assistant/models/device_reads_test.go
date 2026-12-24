package models

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// inventoryHost counts the devices.list calls that would reach the hub: DeviceList and Device each make one, and the
// launchers' health calls it directly.
type inventoryHost struct {
	*serviceHost
	reads atomic.Int32
}

func (h *inventoryHost) DeviceList(ctx context.Context) []assistantwire.Device {
	h.reads.Add(1)
	return h.serviceHost.DeviceList(ctx)
}

func (h *inventoryHost) Device(ctx context.Context, id string) (assistantwire.Device, bool) {
	h.reads.Add(1)
	return h.serviceHost.Device(ctx, id)
}

func (h *inventoryHost) Call(ctx context.Context, device, method string, params, out any) error {
	if device == assistantwire.DeviceAll && method == assistantwire.DeviceDevicesList {
		h.reads.Add(1)
	}
	return h.serviceHost.Call(ctx, device, method, params, out)
}

// want runs fn and fails unless it made n inventory reads.
func (h *inventoryHost) want(t *testing.T, what string, n int32, fn func()) {
	t.Helper()
	before := h.reads.Load()
	fn()
	if got := h.reads.Load() - before; got != n {
		t.Errorf("%s: %d devices.list calls, want %d", what, got, n)
	}
}

// deviceReadsFixture is coldDeviceReadsFixture once its launchers have been listed.
func deviceReadsFixture(t *testing.T) (*Component, *inventoryHost) {
	t.Helper()
	s, h := coldDeviceReadsFixture(t)
	s.ZshrcLaunchers(t.Context(), true)
	return s, h
}

// coldDeviceReadsFixture is computer "server" whose shell defines the wrapper claude-gw, so its node leaves plain
// claude out of its list, with the managed connections gw, gw-b (API keys) and gw-oauth (its own sign-in). Its own
// claude is signed out, so the health table is not empty. The hub has seen none of its launchers.
func coldDeviceReadsFixture(t *testing.T) (*Component, *inventoryHost) {
	t.Helper()
	gateway := httptest.NewServer(http.NotFoundHandler()) // no model catalog
	t.Cleanup(gateway.Close)
	f := newFakeHub().withMachine()
	f.devices = []assistantwire.Device{{ID: "server", Name: "Workstation", Online: true, Reachable: true, ClaudeVersion: "2.1.0"}}
	f.devicesFull = true
	f.zshrc = map[string][]proto.Launcher{"server": {{Name: "claude-gw", Source: "zshrc", BaseURL: "https://gw.example.com"}}}
	s := newTestService(t, f)
	putLaunchers(t, s,
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw", Agent: "claude", BaseURL: gateway.URL, APIKey: "example-key"}},
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw-b", Agent: "claude", BaseURL: gateway.URL, APIKey: "example-key-b"}},
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw-oauth", Agent: "claude", BaseURL: gateway.URL}})
	if err := s.host.Store().PutSetting(t.Context(), LaunchersHealthKey, HealthStore{Records: []LauncherHealth{{
		Machine: "server", Launcher: "claude", Agent: "claude", Channel: proto.NativeChannel("claude"), ChannelKind: proto.ChannelNative,
		State: HealthNotLoggedIn, Kind: ErrKindNotLoggedIn, Source: HealthSourceCheck, CheckedAt: time.Now(),
	}}}); err != nil {
		t.Fatal(err)
	}
	h := &inventoryHost{serviceHost: f}
	s.host = h
	return s, h
}

// What a turn on a pick or a binding goes out as asks for no readiness, so it reads the inventory once. ExecDecl still
// reads the launchers' health, and a dispatch judged on it is still refused where Claude Code is signed out.
func TestExecTurnReadsNoLauncherHealth(t *testing.T) {
	ctx := t.Context()
	s, h := deviceReadsFixture(t)
	native := proto.ExecutionSpec{Runtime: "claude", Channel: proto.NativeChannel("claude"), Model: "opus", Effort: "high"}
	shell := proto.ExecutionSpec{Runtime: "claude", Channel: proto.ShellChannel("claude-gw"), Model: "claude-opus-5-5", Effort: "high"}
	var full ExecDecl
	h.want(t, "the full declaration", 2, func() { full = s.ExecDecl(ctx) })
	if v := full.Judge(native, "server"); !slices.Contains(reasonCodes(v), proto.ReasonChannelNotLoggedIn) {
		t.Fatalf("a dispatch on the signed-out claude: %v, want %s", reasonCodes(v), proto.ReasonChannelNotLoggedIn)
	}
	for _, spec := range []proto.ExecutionSpec{native, shell} {
		p := map[string]any{"effort": spec.Effort}
		var pick ModelPick
		h.want(t, "a pick on "+spec.Channel, 1, func() {
			pick = s.WithExecTurn(ctx, p, ModelPick{MachineID: "server", Runtime: spec.Runtime, Channel: spec.Channel, Model: spec.Model})
		})
		want, ok := full.ExecTurnOn(spec, "server")
		if !ok || !reflect.DeepEqual(p["exec"], want.Turn) || pick.Launcher != want.Launcher || p["launcher"] != want.Launcher || p["effort"] != "high" {
			t.Errorf("a pick on %s goes out as %+v (pick %+v), want %+v", spec.Channel, p, pick, want)
		}
	}
	p := map[string]any{"launcher": "claude-gw"}
	h.want(t, "a binding on claude-gw", 1, func() { s.WithBindingTurn(ctx, p, "claude-gw", shell.Model, shell.Effort) })
	if want, ok := full.ExecTurnOf(shell); !ok || !reflect.DeepEqual(p["exec"], want.Turn) {
		t.Errorf("a binding on claude-gw goes out as %+v, want %+v", p["exec"], want.Turn)
	}
}

// The model profile and the roles a message's context shows are what the full declaration resolves them to, from one
// inventory read; the briefing hints need none.
func TestContextModelsReadNoLauncherHealth(t *testing.T) {
	ctx := t.Context()
	s, h := deviceReadsFixture(t)
	s.CacheLauncherModelRows(ctx, "server", "claude-gw", []proto.AgentModel{{ID: "gw-large", Default: true, Efforts: []string{"low", "high"}, DefaultEffort: "high"}})
	s.host = h.serviceHost
	saveTiersSR(t, s, map[string]ModelTier{
		"deep":  {Launcher: "gw", Model: "claude-opus-5-5", Effort: "high", BriefingStyle: "outcome"},
		"quick": {Launcher: "claude-gw", BriefingStyle: "guided"},
		"plain": {Launcher: "claude", Model: "opus"},
	})
	setCollaborationRoles(t, s, true)
	s.host = h
	resolved := func(tiers map[string]ModelTier) map[string]ModelTier {
		full, stored, out := s.ExecDecl(ctx), s.StoredLaunchers(ctx), map[string]ModelTier{}
		for name, tier := range tiers {
			out[name] = s.resolveTierCandidatesDisplay(ctx, "", tier, stored, full)
		}
		return out
	}

	var profile *ModelProfile
	h.want(t, "the model profile", 1, func() { profile, _, _ = s.ActiveModelProfileResolved(ctx) })
	saved, _, err := s.ActiveModelProfile(ctx)
	if err != nil || profile == nil || !reflect.DeepEqual(profile.Tiers, resolved(saved.Tiers)) || profile.Tiers["quick"].Model != "gw-large" || profile.Tiers["quick"].Effort != "high" {
		t.Fatalf("model profile = %+v (%v), want %+v", profile, err, resolved(saved.Tiers))
	}
	var roles *ModelProfile
	h.want(t, "the roles", 1, func() { roles, err = s.RoleSnapshot(ctx) })
	active, activeErr := s.ActiveTiers(ctx)
	if err != nil || activeErr != nil || !reflect.DeepEqual(roles.Tiers, resolved(active.Tiers)) {
		t.Fatalf("roles = %+v (%v), want %+v (%v)", roles, err, active, activeErr)
	}
	var got, want prompts.Snapshot
	h.want(t, "the briefing hints", 0, func() { got = BriefingHintsSnapshot(ctx, s, got) })
	want.SetBriefingHints(*roles)
	if len(got.BriefingHints) != 2 || !reflect.DeepEqual(got, want) {
		t.Fatalf("briefing hints = %+v, want %+v", got.BriefingHints, want.BriefingHints)
	}
}

// A shell launcher gets a preset's models by its gateway address alone, so it is looked up only when a preset has one,
// and then from one inventory.
func TestShellLauncherPresetReadsTheInventoryOnce(t *testing.T) {
	ctx := t.Context()
	plugin := func(kind, baseURL string) []LauncherPreset {
		return []LauncherPreset{{ID: "team/gw", Extension: "team", Kind: kind, API: "messages", BaseURL: baseURL, Models: []extension.ProviderModel{{ID: "gw-extra"}}}}
	}
	own := []string{"gw-large"}
	for _, tc := range []struct {
		name, launcher string
		presets        []LauncherPreset
		reads          int32
		want           []string
	}{
		{"built-in presets, claude", "claude", nil, 0, own},
		{"built-in presets, a wrapper", "claude-gw", nil, 0, own},
		{"a plugin's direct API", "claude-gw", plugin("api", "https://gw.example.com"), 0, own},
		{"a plugin's launcher without an address", "claude-gw", plugin("launcher", ""), 0, own},
		{"a plugin's gateway, a wrapper on it", "claude-gw", plugin("launcher", "https://GW.example.com/v1/"), 1, []string{"gw-large", "gw-extra"}},
		{"a plugin's gateway, a wrapper on another", "claude-gw", plugin("launcher", "https://other.example.com"), 1, own},
		{"a plugin's gateway, claude left out of the node's list", "claude", plugin("launcher", "https://gw.example.com"), 1, own},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, h := deviceReadsFixture(t)
			h.presets = tc.presets
			h.agentModels = map[string][]proto.AgentModel{tc.launcher: {{ID: "gw-large"}}}
			var res proto.LauncherModels
			var err error
			h.want(t, "the model list", tc.reads, func() { res, err = s.AskLauncherModels(ctx, "server", tc.launcher, false) })
			if ids := availableAgentModelIDs(res.Models); err != nil || res.Agent != "claude" || !slices.Equal(ids, tc.want) {
				t.Fatalf("models of %s = %v on %q (%v), want %v", tc.launcher, ids, res.Agent, err, tc.want)
			}
		})
	}
}

// With built-in presets alone the lookup is skipped only once the hub has a launcher snapshot. A cold one is still
// filled from the nodes, which is what a message's binding then knows the wrapper by; the next lookup reads nothing.
func TestShellLauncherPresetFillsAColdSnapshot(t *testing.T) {
	ctx := t.Context()
	s, h := coldDeviceReadsFixture(t)
	for i, reads := range []int32{1, 0} {
		h.want(t, "the model list", reads, func() {
			if _, err := s.AskLauncherModels(ctx, "server", "claude-gw", false); err != nil {
				t.Fatal(err)
			}
		})
		p := map[string]any{"launcher": "claude-gw"}
		s.WithBindingTurn(ctx, p, "claude-gw", "claude-opus-5-5", "high")
		turn, _ := p["exec"].(proto.ExecTurn)
		if want := (proto.ExecutionSpec{Runtime: "claude", Channel: proto.ShellChannel("claude-gw"), Model: "claude-opus-5-5", Effort: "high"}); turn.Spec != want {
			t.Errorf("message %d goes out as %+v, want %+v", i+1, p, want)
		}
	}
}

// Two picks the store alone shows on one managed channel leave no private profile, and read no computer. Any other
// pair still asks the full declaration, one with the same launcher name on another channel too.
func TestSameManagedChannelReadsNoComputer(t *testing.T) {
	ctx := t.Context()
	s, h := deviceReadsFixture(t)
	on := func(launcher, channel string) ModelPick {
		return ModelPick{Launcher: launcher, Runtime: "claude", Channel: channel, Model: "claude-opus-5-5"}
	}
	for _, tc := range []struct {
		name     string
		from, to ModelPick
		reads    int32
		leaves   bool
	}{
		{"the session's own channel", ModelPick{Launcher: "gw"}, on("gw", "gw"), 0, false},
		{"its own signed-in channel", ModelPick{Launcher: "gw-oauth"}, on("gw-oauth", "gw-oauth"), 0, false},
		{"another API-key channel", ModelPick{Launcher: "gw"}, on("gw-b", "gw-b"), 2, false},
		{"the same name on a signed-in channel", ModelPick{Launcher: "gw"}, on("gw", "gw-oauth"), 2, true},
		{"the same name on the native channel", ModelPick{Launcher: "gw"}, on("gw", proto.NativeChannel("claude")), 2, true},
		{"claude's own sign-in", ModelPick{Launcher: "gw"}, ModelPick{Launcher: "claude"}, 2, true},
		{"a shell wrapper", ModelPick{Launcher: "gw"}, ModelPick{Launcher: "claude-gw"}, 2, true},
		{"a launcher nothing knows", ModelPick{Launcher: "gw"}, ModelPick{Launcher: "gone"}, 2, true},
		{"from an unmanaged launcher", ModelPick{Launcher: "claude-gw"}, on("gw", "gw"), 0, false},
	} {
		var leaves bool
		h.want(t, tc.name, tc.reads, func() { leaves = s.LeavesPrivateProfile(ctx, tc.from, tc.to) })
		if leaves != tc.leaves {
			t.Errorf("%s: leaves the profile: %v, want %v", tc.name, leaves, tc.leaves)
		}
	}
}

// The default permission check finds a launcher the hub has seen from one inventory read. A launcher or a computer it
// has not seen, and a cold launcher cache, still have the computer read again after the node was asked.
func TestTargetMachineLauncherReadsTheInventoryOnce(t *testing.T) {
	ctx := t.Context()
	s, h := deviceReadsFixture(t)
	target := func(what string, reads int32, machine, name, source string) {
		t.Helper()
		var l assistantwire.ConfiguredLauncher
		var ok bool
		h.want(t, what, reads, func() { l, ok = s.TargetMachineLauncher(ctx, machine, name) })
		if ok != (source != "") || ok && (l.Name != name || l.Source != source) {
			t.Errorf("%s: %s on %s = %+v (%v), want source %q", what, name, machine, l, ok, source)
		}
	}
	target("a managed launcher", 1, "server", "gw", "persona")
	target("a shell wrapper", 1, "server", "claude-gw", "zshrc")
	target("claude, which only the inventory names", 1, "server", "claude", "builtin")

	h.mu.Lock()
	h.zshrc["server"] = append(h.zshrc["server"], proto.Launcher{Name: "claude-new", Source: "zshrc"})
	h.mu.Unlock()
	target("a launcher added since", 2, "server", "claude-new", "zshrc")
	target("a computer the hub does not have", 2, "elsewhere", "claude-gw", "")

	s.models.ZshrcMu.Lock()
	s.models.Zshrc = nil
	s.models.ZshrcMu.Unlock()
	target("a cold launcher cache", 2, "server", "gw", "persona") // the nodes are asked in between
}
