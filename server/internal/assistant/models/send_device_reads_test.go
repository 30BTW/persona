package models_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/proto"
)

type inventoryReadsKey struct{}

// readsNode is pickNode's computer with the shell wrapper claude-gw, so its node leaves plain claude out of its list.
// It counts a request's devices.list calls as they leave the manager. presets are the plugins'.
type readsNode struct {
	pickNode
	presets []models.LauncherPreset
}

func (n readsNode) DeviceCall(ctx context.Context, call assistantwire.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case assistantwire.DeviceDevicesList:
		if reads, ok := ctx.Value(inventoryReadsKey{}).(*atomic.Int32); ok {
			reads.Add(1)
		}
		return json.Marshal(map[string]any{"complete": true, "devices": []assistantwire.Device{{ID: n.Machine, Name: n.Machine, Online: true, Reachable: true, ModelConfiguration: true, ClaudeVersion: "2.1.0"}}})
	case assistantwire.DeviceLaunchersList:
		return json.Marshal(models.LauncherListing{Launchers: []proto.Launcher{{Name: "claude-gw", Source: "zshrc", BaseURL: "https://gw.example.com"}}})
	}
	return n.pickNode.DeviceCall(ctx, call)
}

func (n readsNode) AppCall(ctx context.Context, call assistantwire.AppCall) (json.RawMessage, error) {
	if call.AppID == assistantwire.AppPlugins && call.Method == assistantwire.PluginsPresets {
		return json.Marshal(map[string]any{"presets": n.presets})
	}
	return n.pickNode.AppCall(ctx, call)
}

// noGateway is an address nothing listens on: a gateway without a model catalog, and no open connection to hold up the
// clock of a synctest bubble.
const noGateway = "http://127.0.0.1:1"

// readsService is a manager whose conversation "side" runs on launcher, with a managed connection gw, a health record
// and a model profile in use. It has seen no computer's launchers yet.
func readsService(t *testing.T, launcher string, presets []models.LauncherPreset) *assistant.Service {
	t.Helper()
	store := &g.Store{}
	g.Put(t, store, settings.ProfileKey, map[string]any{"machine_id": "server", "main": "main", "launcher": "claude"})
	g.Put(t, store, models.DiscoveredOptInKey, map[string]any{"initialized": true, "enabled": []proto.DiscoveredOptInEntry{{Machine: "server", Launcher: "claude-gw", Enabled: true}}})
	g.Put(t, store, models.LaunchersManagedKey, []models.StoredLauncher{{ManagedLauncher: proto.ManagedLauncher{Name: "gw", Agent: "claude", BaseURL: noGateway, APIKey: "example-key"}}})
	g.Put(t, store, models.LaunchersHealthKey, models.HealthStore{Records: []models.LauncherHealth{{Machine: "server", Launcher: "gw", Agent: "claude", Channel: "gw", ChannelKind: proto.ChannelManaged,
		State: models.HealthOK, Source: models.HealthSourceCheck, CheckedAt: time.Now()}}})
	g.Put(t, store, models.ModelProfilesKey, models.ModelProfiles{Revision: 1, Profiles: []models.ModelProfile{{ID: "p", Name: "P", Tiers: map[string]models.ModelTier{"deep": {Launcher: "gw", Model: "claude-opus-5-5"}}}}})
	g.Put(t, store, models.ModelProfileStateKey, models.ModelProfileState{Active: "p"})
	n := readsNode{pickNode{g.Inventory("server", "main", "side")}, presets}
	for i := range n.Rows {
		n.Rows[i].Launcher, n.Rows[i].Agent, n.Rows[i].Model, n.Rows[i].Effort = launcher, "claude", "claude-opus-5-5", "high"
	}
	return assistant.New(assistant.Options{ID: "assistant", Hub: n, Store: func() assistant.Store { return store }})
}

// message is the params a message to sid goes out with, and the devices.list calls it and its context took.
func message(t *testing.T, s *assistant.Service, sid string) (p map[string]any, sent, shown int32) {
	t.Helper()
	var sendReads atomic.Int32
	p, err := s.SendParams(context.WithValue(t.Context(), inventoryReadsKey{}, &sendReads), assistant.SendParams{MachineID: "server", SessionID: sid, Lang: "en", Params: map[string]any{"text": "hi"}})
	if err != nil {
		t.Fatal(err)
	}
	return p, sendReads.Load(), contextInventoryReads(t, s, sid)
}

// contextInventoryReads is the devices.list calls the context of a message to sid takes.
func contextInventoryReads(t *testing.T, s *assistant.Service, sid string) int32 {
	t.Helper()
	var reads atomic.Int32
	c := s.Context(context.WithValue(t.Context(), inventoryReadsKey{}, &reads), assistantwire.ContextParams{MachineID: "server", SessionID: sid})
	if !strings.Contains(c.Text, "claude-opus-5-5") {
		t.Errorf("the context does not show the model profile:\n%s", c.Text)
	}
	return reads.Load()
}

// A message to a warm conversation reads the inventory for what its pick runs (not for a managed channel's own model)
// and for its launcher's permission modes (not for plain claude). A shell wrapper reads it three times more, for what
// only the computer knows: that it still runs the main chat, and twice which agent it starts; one on a plugin's gateway
// once more, for that preset's models. The context reads it only for the space the conversation belongs to, which a manager
// with node connections of its own finds in their sessions: the models it shows come from the inventory just read.
func TestMessageDeviceReads(t *testing.T) {
	plugin := []models.LauncherPreset{{ID: "team/gw", Extension: "team", Kind: "launcher", BaseURL: "https://gw.example.com", Models: []extension.ProviderModel{{ID: "claude-opus-5-5"}}}}
	for _, tc := range []struct {
		name, launcher, channel, model string
		presets                        []models.LauncherPreset
		reads                          int32
	}{
		{"claude", "claude", proto.NativeChannel("claude"), "opus", nil, 1},
		{"managed", "gw", "gw", "claude-opus-5-5", nil, 1},
		{"shell wrapper", "claude-gw", proto.ShellChannel("claude-gw"), "claude-opus-5-5", nil, 5},
		{"shell wrapper on a plugin's gateway", "claude-gw", proto.ShellChannel("claude-gw"), "claude-opus-5-5", plugin, 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { // its clock stands still while a message is on its way
				s := readsService(t, tc.launcher, tc.presets)
				if r := putPick(t, s, "side", `{"launcher":"`+tc.launcher+`","model":"`+tc.model+`","effort":"high"}`); r.Code != http.StatusOK {
					t.Fatalf("pick: %d %s", r.Code, r.Body)
				}
				message(t, s, "side") // the first message fills the launcher, model and snapshot caches
				p, sent, shown := message(t, s, "side")
				turn, _ := p["exec"].(proto.ExecTurn)
				want := proto.ExecutionSpec{Runtime: "claude", Channel: tc.channel, Model: tc.model, Effort: "high"}
				if turn.Spec != want || p["launcher"] != tc.launcher || p["model"] != tc.model || p["effort"] != "high" || p[assistantwire.DefaultPermissionModeParam] != proto.ModeBypass {
					t.Errorf("message goes out as %+v, want %+v in %s", p, want, proto.ModeBypass)
				}
				if sent != tc.reads || shown != 1 {
					t.Errorf("devices.list calls: %d for the message and %d for its context, want %d and 1", sent, shown, tc.reads)
				}
			})
		})
	}
}

// The main conversation is in the main space, so the context of a message to it looks no computer up. It shows the model
// profile, or the collaboration roles, on the inventory the message has just read, for 3 seconds.
func TestMainContextReadsNoInventory(t *testing.T) {
	for _, roles := range []string{"false", "true"} {
		t.Run("collaboration roles "+roles, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { // its clock stands still while a message is on its way
				s := readsService(t, "claude", nil)
				if r := g.HTTP(t.Context(), s, "full", "PUT", "/api/v1/assistant", `{"collaboration_roles":`+roles+`}`); r.Code != http.StatusOK {
					t.Fatalf("settings: %d %s", r.Code, r.Body)
				}
				if r := putPick(t, s, "main", `{"launcher":"claude","model":"opus","effort":"high"}`); r.Code != http.StatusOK {
					t.Fatalf("pick: %d %s", r.Code, r.Body)
				}
				message(t, s, "main")
				if _, sent, shown := message(t, s, "main"); sent != 1 || shown != 0 {
					t.Errorf("devices.list calls: %d for the message and %d for its context, want 1 and 0", sent, shown)
				}
				time.Sleep(3 * time.Second) // sleep-ok: on the bubble's clock, past the kept list's 3 seconds
				if shown := contextInventoryReads(t, s, "main"); shown != 1 {
					t.Errorf("devices.list calls for a context 3 seconds later: %d, want 1", shown)
				}
			})
		})
	}
}

// The first message after a start, before the hub has seen any computer's launchers, names the shell wrapper its
// conversation runs on as fully as later ones do.
func TestFirstMessageOnAShellWrapperNamesItsExecution(t *testing.T) {
	s := readsService(t, "claude-gw", nil)
	want := proto.ExecutionSpec{Runtime: "claude", Channel: proto.ShellChannel("claude-gw"), Model: "claude-opus-5-5", Effort: "high"}
	for i := range 2 {
		p, _, _ := message(t, s, "side")
		if turn, _ := p["exec"].(proto.ExecTurn); turn.Spec != want || p["launcher"] != "claude-gw" {
			t.Errorf("message %d goes out as %+v, want %+v", i+1, p, want)
		}
	}
}
