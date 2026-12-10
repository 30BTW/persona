package models

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/reqbody"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/secretkey"
)

// serviceHost is the Host the root package's Service is for the component (models_wire.go's modelsHost), as the root's
// tests built that Service: on the root's fake hub (fake_test.go's fakeHub, most with the machine "server"), with an
// in-memory store or none, no device layer (Service.devs nil: no fleet), no trust source and no settings of its own
// saved. The tests that moved here from the root package built such a Service only to reach the component
// (#7891); they run on this host instead, so a change to the component runs them without compiling the root.
//
// Each Host method answers what the root's answers for that Service, and the hub's side keeps the fake hub's field
// names, so the moved tests set and read them as they did. The Host is embedded nil: a method none of these tests
// needs panics instead of answering a guess, and whoever moves the next test adds it here the same way.
type serviceHostStub struct{ Host }

type serviceHost struct {
	serviceHostStub
	*platformtest.FakeBase
	c   *Component
	mux *http.ServeMux

	mu sync.Mutex
	// hello is the hub's manager.hello answer.
	hello assistantwire.Hello
	// sessions are the machines the hub has, each with its sessions; devices, when set, is what devices.list answers
	// instead of one online machine per key of sessions.
	sessions map[string][]proto.Session
	devices  []assistantwire.Device
	// devs is Service.devs (nil: no device layer, as the root's tests' Service has); refs is Service.refs.
	devs DeviceLayer
	refs LauncherSecrets
	// The nodes: launchers.list's answer (nil: the list fails), a machine's own list over it, launchers.models' by
	// launcher, what launchers.managed gave each machine, the calls made, and answers a test gives by method.
	launcherList []proto.Launcher
	zshrc        map[string][]proto.Launcher
	agentModels  map[string][]proto.AgentModel
	managed      map[string][]proto.ManagedLauncher
	calls        []assistantwire.DeviceCall
	nodes        map[string]nodeAnswer
	// offline are the machines whose nodes the test has answer offline (its own answers read it).
	offline map[string]bool
	// catalogNodes: the nodes take launchers.catalog (a node from before it answers unknown method); catalog is what
	// each got.
	catalogNodes bool
	catalog      map[string][]proto.ManagedLauncher
	// The hub's plugins app: the launcher presets and the extensions granted models.
	presets   []LauncherPreset
	modelExts []assistantwire.ModelExtension
	// ownModels: the test sets the hello's models itself, so it gets no fake model.
	ownModels bool
}

// nodeAnswer answers a node method a test arranged (fakeHub.answerNode).
type nodeAnswer func(device string, params json.RawMessage) (any, error)

// newFakeHub is the root's fake hub, with no machine yet: the host before a component is made on it.
func newFakeHub() *serviceHost {
	return &serviceHost{mux: http.NewServeMux(), sessions: map[string][]proto.Session{}, managed: map[string][]proto.ManagedLauncher{},
		offline: map[string]bool{}}
}

// withMachine adds the assistant's machine "server" (no sessions yet).
func (h *serviceHost) withMachine() *serviceHost {
	h.sessions["server"] = nil
	h.hello.Assistant.MachineID = "server"
	return h
}

// newServiceOn is the root's newServiceOn: the component on f with st as its store (nil: none), made as the root's New
// makes it (its secret key, its routes), with the discovered launchers allowed everywhere and the hello's model the
// fake one unless the test set its models (the root's withSettings).
func newServiceOn(t *testing.T, f *serviceHost, st platform.Store) *Component {
	t.Helper()
	f.FakeBase = platformtest.NewBase(t)
	f.SetStore(st)
	f.fakeModel(t)
	c := New(f)
	f.c = c
	c.SetModelsSecret(secretkey.NewWithFallback(""))
	c.ModelPickRoutes()
	c.LastGoodRoutes()
	c.ExecutionRoutes()
	c.ModelConfigRoutes()
	c.PurposeHealthRoutes()
	c.ModelProfileRoutes()
	c.LauncherRoutes()
	c.MachineLauncherRoutes()
	c.LauncherQuotaRoutes()
	c.ProviderProbeRoutes()
	c.ProviderCatalogRoutes()
	c.LauncherImportRoutes()
	c.LauncherHealthRoutes()
	c.discoveredAllowAll = true
	return c
}

// newTestService is the root's newTestService: the component on f with an in-memory store.
func newTestService(t *testing.T, f *serviceHost) *Component {
	t.Helper()
	return newServiceOn(t, f, &platformtest.MemStore{})
}

// newStorelessService is the root's newStorelessService: the component on f with no database.
func newStorelessService(t *testing.T, f *serviceHost) *Component {
	t.Helper()
	return newServiceOn(t, f, nil)
}

// discoveredTestService is the root's discoveredTestService: two workstations with discovered launchers stored, one
// Persona-managed launcher, and the production opt-in gate for discovered launchers.
func discoveredTestService(t *testing.T) (*Component, *serviceHost) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.devices = []assistantwire.Device{
		{ID: "box-a", Name: "Workstation A", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
		{ID: "box-b", Name: "Worker B", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
	}
	boxALaunchers := []proto.Launcher{
		{Name: "claude", Source: "builtin", Agent: "claude"},
		{Name: "codex", Source: "zshrc", Agent: "codex"},
		{Name: "agy", Source: "agy", Agent: "agy", BuiltinCompanion: true, Assistant: true},
		{Name: "dsh", Source: "dsh", Agent: "dsh"},
		{Name: "provider-a", Source: "dsh", Agent: "dsh"},
		{Name: "embedded-rt", Source: "embedded-rt", Agent: "dsh"},
		{Name: "pi-web", Source: "pi-files", Agent: "pi"},
		{Name: "pi", Source: "zshrc", Agent: "pi"},
		{Name: "claude-desktop", Source: proto.SourceClaudeDesktop, Agent: "claude"},
		{Name: "codex-app", Source: proto.SourceCodexApp, Agent: "codex"},
		{Name: "work-shell", Source: "zshrc"},
	}
	boxBLaunchers := []proto.Launcher{
		{Name: "claude", Source: "builtin", Agent: "claude"},
		{Name: "codex", Source: "zshrc", Agent: "codex"},
		{Name: "pi", Source: "zshrc", Agent: "pi"},
		{Name: "provider-b", Source: "dsh", Agent: "dsh"},
	}
	f.zshrc = map[string][]proto.Launcher{
		"box-a": boxALaunchers,
		"box-b": boxBLaunchers,
	}
	s := newServiceOn(t, f, &platformtest.MemStore{})
	s.discoveredAllowAll = false // exercise production opt-in gate
	if New(nil).discoveredAllowAll {
		t.Fatal("production Component must enforce discovered opt-in by default")
	}
	ctx := context.Background()
	if err := s.host.Store().PutSetting(ctx, LaunchersZshrcKey, f.zshrc); err != nil {
		t.Fatal(err)
	}
	// Add one Persona-managed launcher to verify Core managed entries always stay visible.
	managed := []StoredLauncher{{
		ManagedLauncher: proto.ManagedLauncher{
			Name:    "gw-primary",
			Agent:   "claude",
			BaseURL: "https://gw.example.com",
			Model:   "claude-opus-5-5",
		},
		Share: ShareAll,
	}}
	if err := s.host.Store().PutSetting(ctx, LaunchersManagedKey, managed); err != nil {
		t.Fatal(err)
	}
	return s, f
}

// importTestHub is the root's importTestHub: the model service whose machine's shell aliases are aliases (or err).
func importTestHub(t *testing.T, aliases []ZshrcAlias, err error) (*Component, http.Handler) {
	s, f, _ := modelService(t)
	old := ZshrcAliases
	ZshrcAliases = func(context.Context, *Component, string) ([]ZshrcAlias, error) { return aliases, err }
	t.Cleanup(func() { ZshrcAliases = old })
	return s, f
}

// fakeModel gives the hello the root fake hub's model unless the test set its models (fakeHub.fakeModel): a Messages
// API that answers with empty text, as the root's answers a call no test arranged an answer for, under a key of its
// own (ai shares a quota hold by address and credential, and a recycled test port belongs to a new fixture). The
// moved tests only need the hello to name a model: none of them asks it anything (the root's fake fails a JSON-only
// judge prompt instead; a test that asks one moves with that answer added here).
func (h *serviceHost) fakeModel(t *testing.T) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ownModels || h.hello.Models.AI.BaseURL != "" {
		return
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/" { // a node's port probe, not this test's client
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"content": []any{map[string]any{"type": "text", "text": ""}}, "stop_reason": "end_turn"})
	}))
	t.Cleanup(srv.Close)
	key := filepath.Join(t.TempDir(), "key")
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	if err := os.WriteFile(key, []byte(hex.EncodeToString(b)), 0o600); err != nil {
		t.Fatal(err)
	}
	h.hello.Models.AI = ai.Config{BaseURL: srv.URL, APIKeyFile: key, Model: "fake"}
}

// ServeHTTP serves the component's routes, as the root's Service serves them among its own.
func (h *serviceHost) ServeHTTP(w http.ResponseWriter, r *http.Request) { h.mux.ServeHTTP(w, r) }

func (h *serviceHost) Handle(pattern string, fn http.HandlerFunc) {
	h.FakeBase.Handle(pattern, fn)
	h.mux.HandleFunc(pattern, fn)
}

// The hub's side of platform.Base, as the root's Service reads it from its fake hub.

func (h *serviceHost) Hello(context.Context) assistantwire.Hello {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello
}

func (h *serviceHost) Lang(ctx context.Context) i18n.Lang {
	return i18n.Lang(h.Hello(ctx).Locale).Or(i18n.Default)
}

func (h *serviceHost) RequestLang(r *http.Request) i18n.Lang {
	if l := i18n.From(r.Context()); l != "" {
		return l
	}
	return i18n.FromRequest(r).Or(h.Lang(r.Context()))
}

func (h *serviceHost) Devices(context.Context) []assistantwire.Device {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.devicesLocked()
}

func (h *serviceHost) Device(ctx context.Context, id string) (assistantwire.Device, bool) {
	for _, d := range h.Devices(ctx) {
		if d.ID == id {
			return d, true
		}
	}
	return assistantwire.Device{}, false
}

// devicesLocked is devices.list's answer (h.mu held).
func (h *serviceHost) devicesLocked() []assistantwire.Device {
	if h.devices != nil {
		return slices.Clone(h.devices)
	}
	out := []assistantwire.Device{}
	for id := range h.sessions {
		out = append(out, assistantwire.Device{ID: id, Name: id, Online: true, Reachable: true})
	}
	return out
}

func (h *serviceHost) Call(ctx context.Context, device, method string, params, out any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	res, err := h.deviceCall(ctx, assistantwire.DeviceCall{Device: device, Method: method, Params: raw})
	if err != nil || out == nil || len(res) == 0 {
		return err
	}
	return json.Unmarshal(res, out)
}

// deviceCall is the fake hub's answer to a node call the models make (fakeHub.deviceCall).
func (h *serviceHost) deviceCall(_ context.Context, p assistantwire.DeviceCall) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, p)
	if p.Device == assistantwire.DeviceAll && p.Method == assistantwire.DeviceDevicesList {
		return json.Marshal(map[string]any{"devices": h.devicesLocked(), "complete": false, "others": []string(nil)})
	}
	if _, ok := h.sessions[p.Device]; !ok {
		return nil, fmt.Errorf("%w %q", assistantwire.ErrNoDevice, p.Device)
	}
	if answer := h.nodes[p.Method]; answer != nil {
		out, err := answer(p.Device, p.Params)
		if err != nil {
			return nil, err
		}
		return json.Marshal(out)
	}
	var a map[string]any
	_ = json.Unmarshal(p.Params, &a)
	name, _ := a["name"].(string)
	switch p.Method {
	case assistantwire.DeviceLaunchersCheck:
		turn := a["assistant_turn"] == true && launcherAgent(name) == "claude"
		return json.Marshal(proto.LauncherCheck{OK: true, Agent: launcherAgent(name), Model: "m", Answer: "ok", AssistantTurn: turn})
	case assistantwire.DeviceLaunchersRepair:
		return nil, errors.New("unknown method launchers.repair")
	case assistantwire.DeviceLaunchersProbe:
		return json.Marshal(map[string]any{"detail": proto.LauncherDetail{Agent: launcherAgent(name)}})
	case assistantwire.DeviceLaunchersModelCheck:
		return json.Marshal(map[string]any{"agent": launcherAgent(name)})
	case assistantwire.DeviceLaunchersList:
		if a["source"] == proto.ExternalLauncherSource {
			list, ok := h.zshrc[p.Device]
			if !ok {
				list = h.launcherList
			}
			external := []proto.Launcher{}
			for _, l := range list {
				if proto.IsExternalLauncher(l.Name) {
					external = append(external, l)
				}
			}
			return json.Marshal(LauncherListing{Source: proto.ExternalLauncherSource, Launchers: external})
		}
		if l, ok := h.zshrc[p.Device]; ok {
			return json.Marshal(map[string]any{"launchers": l})
		}
		if h.launcherList == nil {
			return nil, errors.New("no launcher list here")
		}
		return json.Marshal(map[string]any{"launchers": h.launcherList})
	case assistantwire.DeviceLaunchersModels:
		list := h.agentModels[name]
		if list == nil {
			list = []proto.AgentModel{}
		}
		return json.Marshal(proto.LauncherModels{Agent: launcherAgent(name), Models: list})
	case DeviceLaunchersCatalog:
		if !h.catalogNodes {
			return nil, fmt.Errorf("unknown method %s", p.Method)
		}
		var m struct {
			Launchers []proto.ManagedLauncher `json:"launchers"`
		}
		_ = json.Unmarshal(p.Params, &m)
		if h.catalog == nil {
			h.catalog = map[string][]proto.ManagedLauncher{}
		}
		h.catalog[p.Device] = m.Launchers
		return json.RawMessage(`{"ok":true}`), nil
	case DeviceLaunchersOwnService:
		return nil, fmt.Errorf("unknown method %s", p.Method)
	case assistantwire.DeviceLaunchersManaged:
		var m struct {
			Launchers []proto.ManagedLauncher `json:"launchers"`
		}
		_ = json.Unmarshal(p.Params, &m)
		h.managed[p.Device] = m.Launchers
		return json.RawMessage(`{"ok":true}`), nil
	case assistantwire.DeviceClaudeAuthStatus:
		return nil, errors.New("unknown method claude.auth_status")
	}
	return json.RawMessage(`{}`), nil
}

// answerNode has the machines' nodes answer method with answer (fakeHub.answerNode).
func (h *serviceHost) answerNode(method string, answer nodeAnswer) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.nodes == nil {
		h.nodes = map[string]nodeAnswer{}
	}
	h.nodes[method] = answer
}

// launcherAgent is the agent a launcher the fake hub's nodes list starts, by its name.
func launcherAgent(name string) string {
	for _, other := range []string{"codex", "gemini", "traex"} {
		if strings.HasPrefix(name, other) {
			return other
		}
	}
	return "claude"
}

// AppCall is the fake hub's answer to the plugins app's methods the models call (fakeHub.AppCall).
func (h *serviceHost) AppCall(_ context.Context, app, method string, _ any, out any) error {
	h.mu.Lock()
	var res any
	switch app + " " + method {
	case assistantwire.AppPlugins + " " + assistantwire.PluginsPresets:
		res = map[string]any{"presets": h.presets}
	case assistantwire.AppPlugins + " " + assistantwire.PluginsVoice:
		res = map[string]any{"plugins": nil}
	case assistantwire.AppPlugins + " " + assistantwire.PluginsModels:
		res = map[string]any{"extensions": h.modelExts}
	case assistantwire.AppPlugins + " " + assistantwire.PluginsNeedTriage:
		res = map[string]any{"names": nil}
	}
	h.mu.Unlock()
	if res == nil {
		return fmt.Errorf("unexpected %s %s", app, method)
	}
	raw, err := json.Marshal(res)
	if err != nil || out == nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// The models' own Host methods, as the root's modelsHost answers them for its tests' Service.

func (h *serviceHost) AssistantID() string { return "" }

func (h *serviceHost) DeviceLayer() DeviceLayer {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.devs
}

func (h *serviceHost) PhysicalDeviceLayer() DeviceLayer { return h.DeviceLayer() }

func (h *serviceHost) FleetOn() bool { return h.DeviceLayer() != nil }

func (h *serviceHost) Standalone() bool { return false }

func (h *serviceHost) Canonical(machine string) string {
	if d := h.DeviceLayer(); d != nil {
		return d.Canonical(machine)
	}
	return machine
}

func (h *serviceHost) SameMachine(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if d := h.DeviceLayer(); d != nil {
		return d.Canonical(a) == d.Canonical(b)
	}
	return a == b
}

func (h *serviceHost) MachinePending(context.Context, string) bool { return false }

func (h *serviceHost) SecretRefs() LauncherSecrets {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.refs
}

// savedSettings are the root's own settings as saved: none in these tests, so what is read is the zero value; false
// when the store cannot be read (Service.savedSettings).
func (h *serviceHost) savedSettings(ctx context.Context) (rootSettings, bool) {
	var v rootSettings
	if st := h.Store(); st != nil {
		if _, err := st.Setting(ctx, "assistant", &v); err != nil {
			return rootSettings{}, false
		}
	}
	return v, true
}

// rootSettings are the fields of the root's Settings the models read.
type rootSettings struct {
	MachineID string `json:"machine_id"`
	Launcher  string `json:"launcher"`
}

// effective is the root's effective: the hello's machine and launcher where the saved settings name none.
func (h *serviceHost) effective(ctx context.Context, v rootSettings) rootSettings {
	def := h.Hello(ctx).Assistant
	if v.MachineID == "" || !slices.Contains(def.Machines, v.MachineID) {
		v.MachineID = def.MachineID
	}
	v.Launcher = cmp.Or(v.Launcher, def.Launcher, "claude")
	return v
}

func (h *serviceHost) Settings(ctx context.Context) SettingsView {
	saved, _ := h.savedSettings(ctx)
	v := h.effective(ctx, saved)
	return NewSettingsView(v.MachineID, "", v.MachineID, v.Launcher, "", nil, false)
}

func (h *serviceHost) SavedLauncher(ctx context.Context) (string, bool) {
	v, ok := h.savedSettings(ctx)
	return v.Launcher, ok
}

func (h *serviceHost) SavedEffectiveLauncher(ctx context.Context) (string, bool) {
	v, ok := h.savedSettings(ctx)
	if !ok {
		return "", false
	}
	return h.effective(ctx, v).Launcher, true
}

func (h *serviceHost) AssistantDefaultLauncher(ctx context.Context) string {
	v, _ := h.savedSettings(ctx)
	return h.effective(ctx, v).Launcher
}

func (h *serviceHost) MainMachine(ctx context.Context) string { return h.Settings(ctx).machineID }

func (h *serviceHost) LauncherNow(ctx context.Context) string {
	if rec, err := h.c.ModelRecord(ctx, "assistant"); err == nil && rec.Binding.Provider != "" {
		return strings.TrimPrefix(rec.Binding.Provider, "launcher.")
	}
	return h.Settings(ctx).launcher
}

func (h *serviceHost) MachineByName(ctx context.Context, id string) (assistantwire.Device, bool) {
	list := h.Devices(ctx)
	for _, m := range list {
		if m.ID == id {
			return m, true
		}
	}
	for _, m := range list {
		if strings.EqualFold(m.Name, id) || strings.EqualFold(m.SSHHost, id) {
			return m, true
		}
	}
	return assistantwire.Device{}, false
}

// AdmissionLauncherGroups is the root's admissionLauncherGroups: the launcher groups of the admission setting as
// saved, and whether the gate is on (Enabled nil means on). With no store, nothing saved or a store that cannot be
// read, that is the zero AdmissionSettings: no launcher groups and the gate on (Service.admissionSettings, whose
// cache these tests never fill). The root reads this key; a test that saves it gets its own groups here too.
func (h *serviceHost) AdmissionLauncherGroups(ctx context.Context) ([]LauncherGroup, bool) {
	var v assistantwire.AdmissionSettings
	if st := h.Store(); st != nil {
		if _, err := st.Setting(ctx, "assistant.admission", &v); err != nil {
			v = assistantwire.AdmissionSettings{}
		}
	}
	return v.LauncherGroups, v.Enabled == nil || *v.Enabled
}

// OrcaChatDefault: the root's test Service is given no OrcaChats (Options{}), so no computer starts New Agents as Orca
// chats and a default opens nowhere else (Service.orcaChatDefault).
func (h *serviceHost) OrcaChatDefault(context.Context, assistantwire.Device, map[string]any, string) map[string]any {
	return nil
}

// ProfileChanged: of what the root does when the profile changes, the launcher lists are the models'.
func (h *serviceHost) ProfileChanged(context.Context) { h.c.InvalidateLauncherListCache("") }

// StartEventWrite runs write on its own goroutine, as the root's does before its Service runs.
func (h *serviceHost) StartEventWrite(write func()) { go write() }

func (h *serviceHost) HistoryTimeout() time.Duration { return 5 * time.Second }

func (h *serviceHost) MissingCode(text string) string {
	t := strings.ToLower(text)
	switch {
	case strings.Contains(t, "command not found: claude") || strings.Contains(t, "claude: command not found") ||
		strings.Contains(t, "claude not found"):
		return proto.CodeClaudeMissing
	case strings.Contains(t, "command not found"):
		return proto.CodeLauncherMissing
	}
	return ""
}

// The root's per-request device list memo (devices_list_cache.go): the fake keeps no list, only the marks the models
// read, and the models' settings memo the root's memo turns on with it. WithRequestDevices is left to the nil Host: the
// root's seeds the memo with the devices it is given, which Devices would then answer, and no moved test reaches it.

type requestDeviceMemoKey struct{}

func (h *serviceHost) WithRequestDeviceMemo(ctx context.Context) context.Context {
	return context.WithValue(WithSettingsMemo(ctx), requestDeviceMemoKey{}, true)
}

func (h *serviceHost) WithoutRequestDeviceMemo(ctx context.Context) context.Context {
	if !h.InRequestDeviceMemo(ctx) {
		return ctx
	}
	ctx = context.WithValue(ctx, requestDeviceMemoKey{}, nil)
	return context.WithValue(ctx, SettingsMemoKey{}, nil)
}

func (h *serviceHost) InRequestDeviceMemo(ctx context.Context) bool {
	on, _ := ctx.Value(requestDeviceMemoKey{}).(bool)
	return on
}

// The root's test helpers the moved tests use, for the component on serviceHost.

// modelService is the root's modelService: the component on a hub with the machine server whose hello has no model
// connection (the test sets h.hello.Models), and its store.
func modelService(t *testing.T) (*Component, *serviceHost, *platformtest.MemStore) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.ownModels = true
	st := &platformtest.MemStore{}
	return newServiceOn(t, f, st), f, st
}

// scopeService is the root's scopeService: modelService's component with three computers, "server" (the assistant's),
// "mac", and "work" (carrying legacy WorkMachines metadata), whose nodes take launchers.catalog.
func scopeService(t *testing.T) (*Component, *serviceHost) {
	t.Helper()
	s, f, _ := modelService(t)
	f.sessions["mac"], f.sessions["work"] = nil, nil
	f.hello.Assistant.WorkMachines = []string{"work"}
	f.catalogNodes = true
	return s, f
}

// launcherTestService is the root's launcherTestService: modelService's component with its routes served.
func launcherTestService(t *testing.T) (*Component, http.Handler) {
	s, h, _ := modelService(t)
	return s, h
}

// modelRequest is the root's modelRequest: method on the model configuration, or on its purpose id.
func modelRequest(s *Component, method, id, body string) *httptest.ResponseRecorder {
	path := "/api/v1/model-config"
	if id != "" {
		path += "/purposes/" + id
	}
	r := httptest.NewRecorder()
	s.host.(*serviceHost).ServeHTTP(r, httptest.NewRequest(method, path, strings.NewReader(body)))
	return r
}

// request is the root's request (testkit_fleet's serve): method on path as the app asks it.
func request(s *Component, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set(feedwindow.Header, feedwindow.Feature) // testkit_todo's asApp
	w := httptest.NewRecorder()
	s.host.(*serviceHost).ServeHTTP(w, r)
	return w
}

// getJSON is the root's getJSON (testkit_launcher): GET path's body, failing the test on anything but 200.
func getJSON(t *testing.T, s *Component, path string) []byte {
	t.Helper()
	w := request(s, "GET", path, "")
	if w.Code != 200 {
		t.Fatalf("GET %s: %d %s", path, w.Code, w.Body)
	}
	return w.Body.Bytes()
}

// launcherNamesAt is the root's launcherNamesAt (testkit_launcher): what GET path offers, in order.
func launcherNamesAt(t *testing.T, s *Component, path string) []string {
	t.Helper()
	var body struct {
		Launchers []LauncherWithHealth `json:"launchers"`
	}
	raw := getJSON(t, s, path)
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	names := make([]string, 0, len(body.Launchers))
	for _, l := range body.Launchers {
		names = append(names, l.Name)
	}
	return names
}

// customIDs is the root's customIDs (models_custom_test): the ids of a /model list's custom entries, in order.
func customIDs(res proto.LauncherModels) []string {
	var out []string
	for _, m := range res.Models {
		if m.Custom {
			out = append(out, m.ID)
		}
	}
	return out
}

// machineModels is the root's machineModels (models_custom_test): the /model list of launcher on machine.
func machineModels(t *testing.T, s *Component, machine, launcher string) proto.LauncherModels {
	t.Helper()
	r := request(s, "GET", "/api/v1/machines/"+machine+"/launchers/"+launcher+"/models", "")
	if r.Code != http.StatusOK {
		t.Fatalf("models: %d %s", r.Code, r.Body.String())
	}
	var res proto.LauncherModels
	if err := json.Unmarshal(r.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	return res
}

// mustManagedForNodes is the root's mustManagedForNodes (models_test): what the nodes are given, failing the test on
// an error.
func mustManagedForNodes(t *testing.T, s *Component, ctx context.Context) []proto.ManagedLauncher {
	t.Helper()
	list, err := s.ManagedForNodes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// purposeOf is the root's purposeOf: the purpose id as the model configuration route answers it.
func purposeOf(t *testing.T, s *Component, id string) ModelPurpose {
	t.Helper()
	r := modelRequest(s, "GET", id, "")
	if r.Code != 200 {
		t.Fatalf("%s: %d %s", id, r.Code, r.Body.String())
	}
	var out struct {
		Purpose ModelPurpose `json:"purpose"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Purpose
}

// modelRecordOf is what s's model configuration has purpose set to.
func modelRecordOf(t *testing.T, s *Component, purpose string) ModelRecord {
	t.Helper()
	r, err := s.ModelRecord(context.Background(), purpose)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// setModel sets purpose to b in s's model configuration.
func setModel(t *testing.T, s *Component, purpose string, b assistantwire.ModelBinding) {
	t.Helper()
	r := modelRecordOf(t, s, purpose)
	if err := s.SaveModel(context.Background(), purpose, ModelRecord{Revision: r.Revision, Binding: b}); err != nil {
		t.Fatal(err)
	}
}

func rpcCode(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

func storeProfiles(t *testing.T, st *platformtest.MemStore, profiles ...ModelProfile) {
	t.Helper()
	if err := st.PutSetting(context.Background(), ModelProfilesKey, ModelProfiles{Revision: 1, Profiles: profiles}); err != nil {
		t.Fatal(err)
	}
}

func profileStoreSnapshot(st *platformtest.MemStore) (map[string][]byte, int) {
	return maps.Clone(st.RawPrefix("")), st.Puts()
}

func requireProfileStoreUnchanged(t *testing.T, st *platformtest.MemStore, values map[string][]byte, puts int) {
	t.Helper()
	got, n := profileStoreSnapshot(st)
	if !reflect.DeepEqual(got, values) || n != puts {
		t.Fatalf("failed or no-op operation changed stored settings: writes %d -> %d", puts, n)
	}
}

func providerSettings(st *platformtest.MemStore) (map[string][]byte, int) {
	result := maps.Clone(st.RawPrefix(""))
	for key, value := range result {
		result[key] = bytes.Clone(value)
	}
	return result, st.Puts()
}

// withRequestLang is the root's withRequestLang: r with its Accept-Language in its context.
func withRequestLang(r *http.Request) *http.Request {
	if l := i18n.FromRequest(r); l != "" {
		return r.WithContext(i18n.With(r.Context(), l))
	}
	return r
}

// serveHTTP is the root's serveHTTP (bus.go): an app's request the hub relayed (http.request), answered by h's
// routes, an error that is an i18n.Message in the request's language, else in fallback's (the user's).
func serveHTTP(ctx context.Context, h http.Handler, p assistantwire.HTTPRequest, fallback func(context.Context) i18n.Lang) (assistantwire.HTTPResponse, error) {
	target := p.Path
	if p.Query != "" {
		target += "?" + p.Query
	}
	ctx = p.WithContext(ctx)
	r, err := http.NewRequestWithContext(ctx, p.Method, target, bytes.NewReader(p.Body))
	if err != nil {
		return assistantwire.HTTPResponse{}, &rpc.Error{Code: bus.CodeInvalidParams, Message: err.Error()}
	}
	r.Header = p.CanonicalHeader()
	r.ContentLength = int64(len(p.Body))
	if len(p.Body) > 0 {
		r.Body = reqbody.NewRelayed(p.Body)
	}
	r = withRequestLang(r)
	w := &relayRecorder{header: http.Header{}, lang: func() i18n.Lang {
		if l := i18n.FromRequest(r); l != "" {
			return l
		}
		if fallback != nil {
			return fallback(ctx)
		}
		return ""
	}}
	h.ServeHTTP(w, r)
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return assistantwire.HTTPResponse{ShareAuthority: w.shareAuthority, AssistantShareAuthority: w.assistantShareAuthority, Status: w.status, Header: w.header, Body: w.body.Bytes()}.WithBodyGzip(p.AcceptBodyGzip), nil
}

// relayRecorder is the root's recorder (bus.go): a response kept to send back whole.
type relayRecorder struct {
	shareAuthority          *devicewire.ShareAuthority
	assistantShareAuthority *devicewire.AssistantShareAuthority
	header                  http.Header
	status                  int
	body                    bytes.Buffer
	lang                    func() i18n.Lang
}

func (w *relayRecorder) Lang() i18n.Lang {
	if w.lang == nil {
		return ""
	}
	return w.lang()
}

func (w *relayRecorder) SetShareAuthority(a devicewire.ShareAuthority) { w.shareAuthority = &a }
func (w *relayRecorder) SetAssistantShareAuthority(a devicewire.AssistantShareAuthority) {
	w.assistantShareAuthority = &a
}
func (w *relayRecorder) Header() http.Header { return w.header }
func (w *relayRecorder) Grow(n int)          { w.body.Grow(n) }
func (w *relayRecorder) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.body.Write(p)
}
func (w *relayRecorder) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}

const fakeKey = "sk-test-probe-0123456789"

func launcherCall(t *testing.T, mux http.Handler, method, path, body string) (int, string) {
	t.Helper()
	r := httptest.NewRecorder()
	mux.ServeHTTP(r, httptest.NewRequest(method, path, strings.NewReader(body)))
	return r.Code, r.Body.String()
}

func putLaunchers(t *testing.T, s *Component, list ...StoredLauncher) {
	t.Helper()
	if err := s.PutSetting(context.Background(), LaunchersManagedKey, list); err != nil {
		t.Fatal(err)
	}
}

type probeRoundTrip func(*http.Request) (*http.Response, error)

func (f probeRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Intercept every request, including those with the official hostname: no test contacts DeepSeek.
func interceptProbe(t *testing.T, f probeRoundTrip) {
	t.Helper()
	old := http.DefaultTransport
	http.DefaultTransport = f
	t.Cleanup(func() { http.DefaultTransport = old })
}

func probeResponse(r *http.Request, status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}
}

// noCatalog is the root's noCatalog (testkit_models): a fake gateway without a model catalog. Since #25509 a read of
// the provider list starts a background GET /v1/models per managed gateway; it answers that and local node port probes
// 404, so h sees only the calls under test.
func noCatalog(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && (r.URL.Path == "/v1/models" || r.URL.Path == "/" && (r.UserAgent() == "persona-ports" || r.UserAgent() == compat.PortProbeAgent)) {
			http.NotFound(w, r)
			return
		}
		h(w, r)
	})
}

// jsonText is v as JSON text (the root's inbox_group.go).
func jsonText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func healthState(s *Component, machine, launcher string) LauncherHealth {
	r, _ := s.LauncherHealth(context.Background(), machine, launcher)
	return r
}

// viaDevs answers model.http as a node would, or with err.
type viaDevs struct {
	DeviceLayer
	calls atomic.Int32
	viaMu sync.Mutex
	err   error
	saw   proto.ModelHTTPParams
}

func (d *viaDevs) getErr() error                { d.viaMu.Lock(); defer d.viaMu.Unlock(); return d.err }
func (d *viaDevs) Has(id string) bool           { return id == "server" }
func (d *viaDevs) Canonical(id string) string   { return id }
func (d *viaDevs) List() []devices.Summary      { return nil }
func (d *viaDevs) ConnectedAt(string) time.Time { return time.Time{} }
func (d *viaDevs) CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	d.calls.Add(1)
	if method != proto.MethodModelHTTP || id != "server" {
		return nil, fmt.Errorf("unexpected %s on %s", method, id)
	}
	if err := d.getErr(); err != nil {
		return nil, err
	}
	var p proto.ModelHTTPParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	d.viaMu.Lock()
	d.saw = p
	d.viaMu.Unlock()
	req, _ := http.NewRequestWithContext(ctx, cmp.Or(p.Method, http.MethodPost), p.URL, bytes.NewReader(p.Body))
	if hdr := http.Header(p.Header).Clone(); hdr != nil {
		req.Header = hdr
	}
	req.Header.Set("X-Sent-By", "node")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return json.Marshal(proto.ModelHTTPAnswer{Status: resp.StatusCode, Header: resp.Header, Body: body})
}

// fakeLauncherSecrets is a provider extension for exv:// references, with what extmgr keeps of launcher keys: values
// by reference, every resolution that reached the provider noted, a kept value answering until it is revoked.
type fakeLauncherSecrets struct {
	mu       sync.Mutex
	values   map[string]string
	resolved []string // reference|launcher|machine
	forgot   []string
	// keeps: keep values as extmgr does (off: every use asks the provider). kept is what is kept, by
	// reference|launcher|machine; away: references whose provider cannot be asked now (not signed in).
	keeps bool
	kept  map[string]string
	away  map[string]bool
	// channelAsks counts ChannelSecret calls: a channel's key asks only on a save or a rotation.
	channelAsks int
}

func keptName(ref, launcher, machine string) string { return ref + "|" + launcher + "|" + machine }

// resolve is the provider's answer for ref, as extmgr's resolveSecret takes it (f.mu held): a revoking failure drops
// what is kept of ref.
func (f *fakeLauncherSecrets) resolve(ref, launcher, machine string) (string, error) {
	f.resolved = append(f.resolved, keptName(ref, launcher, machine))
	if f.away[ref] {
		return "", extmgr.NewSecretError("not_signed_in", i18n.Args{"provider": "Example Vault"})
	}
	if v, ok := f.values[ref]; ok {
		return v, nil
	}
	for k := range f.kept {
		if strings.HasPrefix(k, ref+"|") {
			delete(f.kept, k)
		}
	}
	return "", extmgr.NewSecretError("not_found", i18n.Args{"provider": "Example Vault"})
}

func (f *fakeLauncherSecrets) keep(ref, launcher, machine, v string) {
	if f.kept == nil {
		f.kept = map[string]string{}
	}
	for k := range f.kept {
		if strings.HasPrefix(k, ref+"|"+launcher+"|") {
			f.kept[k] = v
		}
	}
	f.kept[keptName(ref, launcher, machine)] = v
}

func (f *fakeLauncherSecrets) LauncherSecret(_ context.Context, ref, launcher, machine string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.kept[keptName(ref, launcher, machine)]
	if ok && f.keeps {
		return v, nil
	}
	fresh, err := f.resolve(ref, launcher, machine)
	switch {
	case err == nil:
		f.keep(ref, launcher, machine, fresh)
	case ok && f.keeps && f.away[ref]:
		return v, nil
	}
	return fresh, err
}

func (f *fakeLauncherSecrets) RefreshLauncherSecret(_ context.Context, ref, launcher, machine string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, err := f.resolve(ref, launcher, machine)
	if err == nil {
		f.keep(ref, launcher, machine, v)
	}
	return err
}

// ChannelSecret asks the provider every time, keeping nothing (extmgr's does the same): noted as ref|channel|.
func (f *fakeLauncherSecrets) ChannelSecret(_ context.Context, ref, channel string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.channelAsks++
	return f.resolve(ref, channel, "")
}

func (f *fakeLauncherSecrets) ForgetLauncherSecrets(launcher string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forgot = append(f.forgot, launcher)
	for k := range f.kept {
		if strings.Split(k, "|")[1] == launcher {
			delete(f.kept, k)
		}
	}
}

func (f *fakeLauncherSecrets) RetainLauncherSecrets(_ context.Context, keep func(launcher, machine, reference string) bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k := range f.kept {
		p := strings.Split(k, "|")
		if !keep(p[1], p[2], p[0]) {
			delete(f.kept, k)
			f.forgot = append(f.forgot, k)
		}
	}
}

func (f *fakeLauncherSecrets) SecretProviderOf(ref string) (extension.SecretProvider, bool) {
	if !strings.HasPrefix(ref, "exv://") {
		return extension.SecretProvider{}, false
	}
	return extension.SecretProvider{Extension: "example-vault", Contribution: "vault", Name: "Example Vault"}, true
}

func (f *fakeLauncherSecrets) SecretReference(_ context.Context, ref string) *extmgr.SecretReferenceView {
	return &extmgr.SecretReferenceView{Provider: "example-vault", ProviderName: "Example Vault", Reference: ref, Title: "Item › " + ref[strings.LastIndex(ref, "/")+1:]}
}
