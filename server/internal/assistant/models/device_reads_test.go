package models

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/devicelist"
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

// recentInventoryHost also keeps the last inventory for a few seconds of now, as the manager does. reads counts the calls
// that still reach the hub, which answers with hub.
type recentInventoryHost struct {
	*inventoryHost
	t     *testing.T
	now   time.Time
	cache *devicelist.Cache[[]assistantwire.Device]
	hub   func() ([]assistantwire.Device, error)
}

func (h *recentInventoryHost) DeviceList(ctx context.Context) []assistantwire.Device {
	list, _ := h.cache.Read(ctx, func(context.Context) ([]assistantwire.Device, error) {
		h.reads.Add(1)
		return h.hub()
	})
	return slices.Clone(list)
}

func (h *recentInventoryHost) Device(ctx context.Context, id string) (assistantwire.Device, bool) {
	list := h.DeviceList(ctx)
	if i := slices.IndexFunc(list, func(d assistantwire.Device) bool { return d.ID == id }); i >= 0 {
		return list[i], true
	}
	return assistantwire.Device{}, false
}

// AdmissionLauncherGroups stands for all a declaration asks besides the computers, some of which can start a refresh that
// pushes launchers to them.
func (h *recentInventoryHost) AdmissionLauncherGroups(ctx context.Context) ([]LauncherGroup, bool) {
	if _, cached := devicelist.LiveContext(ctx); cached {
		h.t.Error("more than the inventory read may take a recent inventory")
	}
	return h.inventoryHost.AdmissionLauncherGroups(ctx)
}

// has makes the hub answer with devices.
func (h *recentInventoryHost) has(devices ...assistantwire.Device) {
	h.hub = func() ([]assistantwire.Device, error) { return devices, nil }
}

// hasAfter is has once the hub has answered its next calls, times of them, with no computers and err.
func (h *recentInventoryHost) hasAfter(times int, err error, devices ...assistantwire.Device) {
	h.hub = func() ([]assistantwire.Device, error) {
		if times--; times >= 0 {
			return nil, err
		}
		return devices, nil
	}
}

// coolLaunchers forgets the launcher snapshot, as after a start of the manager.
func coolLaunchers(s *Component) {
	s.models.ZshrcMu.Lock()
	defer s.models.ZshrcMu.Unlock()
	s.models.Zshrc, s.models.ZshrcSync = nil, nil
}

func onlineComputer(id string) assistantwire.Device {
	return assistantwire.Device{ID: id, Name: id, Online: true, Reachable: true, ClaudeVersion: "2.1.0"}
}

// recentInventoryFixture is deviceReadsFixture on a recentInventoryHost whose hub has "server", with a model profile in
// use and no default computer, so that the model of its tier quick is the one of the first computer online: gw-large on
// "server", gw-small on "laptop". A live read of the tiers takes one call for the declaration and one for each tier.
func recentInventoryFixture(t *testing.T) (*Component, *recentInventoryHost) {
	t.Helper()
	s, f := deviceReadsFixture(t)
	for machine, model := range map[string]string{"server": "gw-large", "laptop": "gw-small"} {
		s.CacheLauncherModelRows(t.Context(), machine, "claude-gw", []proto.AgentModel{{ID: model, Default: true, Efforts: []string{"low", "high"}, DefaultEffort: "high"}})
	}
	saveTiersSR(t, s, map[string]ModelTier{"deep": {Launcher: "gw", Model: "claude-opus-5-5", Effort: "high"}, "quick": {Launcher: "claude-gw"}})
	f.hello.Assistant.MachineID = ""
	h := &recentInventoryHost{inventoryHost: f, t: t, now: time.Now()}
	h.cache = devicelist.New[[]assistantwire.Device](func() time.Time { return h.now })
	h.cache.SetEventDriven(false)
	h.has(onlineComputer("server"))
	s.host = h
	return s, h
}

// What a message's context shows of the models takes the inventory the manager read in the last 3 seconds, as the
// message itself has just done, and is what a live read gives. Then, and once the computers changed, the hub is asked.
// When a read gives no computers, the one that follows (#39230) is live, also after a recent inventory without any: the
// hub is asked no more often than by a live read, and the same is shown.
func TestContextModelsTakeARecentInventory(t *testing.T) {
	ctx := t.Context()
	for name, show := range map[string]func(*Component) (*ModelProfile, error){
		"model profile": func(s *Component) (*ModelProfile, error) {
			p, _, err := s.ActiveModelProfileResolved(ctx)
			return p, err
		},
		"roles": func(s *Component) (*ModelProfile, error) { return s.RolesShown(ctx) },
	} {
		t.Run(name, func(t *testing.T) {
			s, h := recentInventoryFixture(t)
			live := func(what string, reads int32) map[string]ModelTier {
				t.Helper()
				var p *ModelProfile
				var err error
				h.want(t, what+", read live", reads, func() { p, err = s.RoleSnapshot(ctx) })
				if err != nil || p == nil {
					t.Fatalf("%s, read live: %+v, %v", what, p, err)
				}
				return p.Tiers
			}
			shown := func(what string, reads int32, want map[string]ModelTier) {
				t.Helper()
				var p *ModelProfile
				var err error
				h.want(t, what, reads, func() { p, err = show(s) })
				if err != nil || p == nil || !reflect.DeepEqual(p.Tiers, want) {
					t.Errorf("%s shows %+v (%v), want %+v", what, p, err, want)
				}
			}
			h.has(onlineComputer("laptop"))
			laptop := live("laptop", 3)
			h.has(onlineComputer("server"))
			server := live("server", 3)
			if server["quick"].Model != "gw-large" || laptop["quick"].Model != "gw-small" {
				t.Fatalf("quick is %+v on server and %+v on laptop", server["quick"], laptop["quick"])
			}
			shown("right after the message", 0, server)
			h.now = h.now.Add(3 * time.Second)
			shown("3 seconds later", 1, server)

			h.has(onlineComputer("laptop"))
			shown("a change the manager has not heard of", 0, server)
			h.cache.Invalidate()
			shown("the computers changed", 1, laptop)

			offline := errors.New("not connected to the hub")
			for _, tc := range []struct {
				name        string
				emptyRecent bool // the manager has just read an inventory without computers
				cold        bool // no launcher snapshot is loaded
				times       int  // the hub's calls without computers, from now on
				err         error
				live, shown int32
			}{
				{"one read fails", false, false, 1, offline, 4, 2},
				{"every read fails", false, false, 100, offline, 4, 4},
				{"one read fails, cold", false, true, 1, offline, 4, 2},
				{"every read fails, cold", false, true, 100, offline, 4, 4},
				{"one read is empty", false, false, 1, nil, 4, 2},
				{"every read is empty", false, false, 100, nil, 4, 4},
				{"the recent inventory is empty", true, false, 1, nil, 4, 1},
				{"the recent inventory is empty, cold", true, true, 0, nil, 3, 1},
				{"the recent inventory is empty and every read fails", true, false, 100, offline, 4, 3},
				{"the recent inventory is empty and every read is empty", true, false, 100, nil, 4, 3},
			} {
				begin := func(times int) {
					h.cache.Invalidate()
					if tc.emptyRecent {
						h.has()
						h.DeviceList(ctx)
					}
					h.hasAfter(times, tc.err, onlineComputer("server"))
					if tc.cold {
						coolLaunchers(s)
					}
				}
				begin(tc.times)
				want := live(tc.name, tc.live)
				if tc.emptyRecent && !tc.cold {
					tc.times-- // the recent inventory is the first of them
				}
				begin(tc.times)
				shown(tc.name, tc.shown, want)
			}
		})
	}
}

// Right after a context was shown from a recent inventory, what acts on the computers still reads them live: the roles a
// start takes, a pick, the default permission check and the full declaration.
func TestActingAfterAShownContextReadsLive(t *testing.T) {
	ctx := t.Context()
	s, h := recentInventoryFixture(t)
	shown := func() {
		t.Helper()
		h.has(onlineComputer("server"))
		h.DeviceList(ctx)
		h.has(onlineComputer("laptop"))
		h.want(t, "the context", 0, func() {
			if p, err := s.RolesShown(ctx); err != nil || p.Tiers["quick"].Model != "gw-large" {
				t.Errorf("the context shows %+v (%v), want the recent inventory", p, err)
			}
		})
	}
	shown()
	h.want(t, "the roles of a start", 3, func() {
		if p, err := s.RoleSnapshot(ctx); err != nil || p.Tiers["quick"].Model != "gw-small" {
			t.Errorf("roles = %+v (%v), want laptop's", p, err)
		}
	})
	shown()
	h.want(t, "a pick", 1, func() {
		p := map[string]any{}
		s.WithExecTurn(ctx, p, ModelPick{MachineID: "laptop", Runtime: "claude", Channel: proto.NativeChannel("claude"), Model: "opus"})
		if _, ok := p["exec"].(proto.ExecTurn); !ok {
			t.Errorf("a pick on laptop goes out as %+v", p)
		}
	})
	shown()
	h.want(t, "the default permission check", 1, func() {
		if l, ok := s.TargetMachineLauncher(ctx, "laptop", "claude"); !ok {
			t.Errorf("claude on laptop = %+v, not found", l)
		}
	})
	shown()
	h.want(t, "the full declaration", 2, func() {
		if d := s.ExecDecl(ctx); len(d.Machines) != 1 || d.Machines["laptop"].Machine == "" {
			t.Errorf("machines = %+v, want laptop", d.Machines)
		}
	})
}

// A cold launcher snapshot is loaded with each computer's connection state and then kept, so a shown profile that loads
// it reads the inventory live.
func TestContextModelsLoadAColdSnapshotLive(t *testing.T) {
	ctx := t.Context()
	s, h := recentInventoryFixture(t)
	h.DeviceList(ctx)
	h.has(assistantwire.Device{ID: "server", Name: "server"})
	coolLaunchers(s)
	h.want(t, "the model profile", 1, func() { _, _, _ = s.ActiveModelProfileResolved(ctx) })
	s.models.ZshrcMu.Lock()
	defer s.models.ZshrcMu.Unlock()
	if got := s.models.ZshrcSync["server"]; got.State != "offline" {
		t.Errorf("server in the loaded snapshot = %+v, want offline", got)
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
