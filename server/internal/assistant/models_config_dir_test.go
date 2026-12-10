//go:build !assistant_shard || assistant_models

package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
)

// A new conversation starts in the chosen profile unless it names its own, is a guest's or runs on another agent; a
// node too old for config_dir starts it as before.
func TestNewConversationStartsInTheMainChatsProfile(t *testing.T) {
	for _, tc := range []struct {
		name  string
		p     StartParams
		older bool
		want  any // nil: not sent
	}{
		{"chosen", StartParams{Text: "hello", Untitled: true}, false, models.AssistantConfigDirLegacy},
		{"own", StartParams{Text: "hello", Untitled: true, ConfigDir: "~/.config/claude-assistant"}, false, "~/.config/claude-assistant"},
		{"guest", StartParams{Text: "hello", Untitled: true, GuestTools: []string{}}, false, nil},
		{"codex", StartParams{Text: "hello", Untitled: true, Launcher: "codex"}, false, nil},
		{"older node", StartParams{Text: "hello", Untitled: true}, true, nil},
		// A purpose that inherits from Agents, not the main chat, starts there too: an extension's /agent (#10859).
		{"lark.agent", StartParams{Text: "hello", Untitled: true, Purpose: "lark.agent"}, false, models.AssistantConfigDirLegacy},
		{"lark.agent guest", StartParams{Text: "hello", Untitled: true, Purpose: "lark.agent", GuestTools: []string{}}, false, nil},
		// The Inbox AI twin acts on what strangers sent: it stays in Persona's own profile, away from the user's setup.
		{"inbox.agent", StartParams{Text: "hello", Untitled: true, Purpose: models.PurposeAgent, Origin: OriginInbox}, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHub().withMachine()
			f.settings = &Settings{MachineID: "server"}
			f.refuseConfigDir = tc.older
			s := newTestService(t, f)
			setModel(t, s, "assistant", ModelBinding{ConfigDir: models.AssistantConfigDirLegacy})
			if _, err := s.Start(context.Background(), tc.p); err != nil {
				t.Fatal(err)
			}
			if len(f.sends) != 1 {
				t.Fatalf("%d starts", len(f.sends))
			}
			if got := f.sends[0]["config_dir"]; got != tc.want {
				t.Fatalf("config_dir = %v, want %v", got, tc.want)
			}
		})
	}
	// A launcher whose agent the hub cannot tell (the machine's list did not come) is asked for in the profile: the node
	// refuses one before starting anything for another agent than Claude Code, and the start goes again without it, as
	// on a node too old for one (#6884).
	t.Run("codex the hub cannot tell", func(t *testing.T) {
		f := newFakeHub().withMachine()
		f.settings = &Settings{MachineID: "server"}
		f.launcherList = nil
		var asked []any // config_dir of every assistant.send, refused or not (written under f.mu)
		f.onAssistantSend = func(_ *fakeHub, p map[string]any) { asked = append(asked, p["config_dir"]) }
		s := newTestService(t, f)
		setModel(t, s, "assistant", ModelBinding{ConfigDir: models.AssistantConfigDirLegacy})
		if _, err := s.Start(context.Background(), StartParams{Text: "hello", Untitled: true, Launcher: "codex-work"}); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if want := []any{models.AssistantConfigDirLegacy, nil}; !slices.Equal(asked, want) || len(f.sends) != 1 || f.sends[0]["launcher"] != "codex-work" {
			t.Fatalf("asked the node in %v, started as %v", asked, f.sends)
		}
	})
	t.Run("not chosen", func(t *testing.T) {
		f := newFakeHub().withMachine()
		f.settings = &Settings{MachineID: "server"}
		s := newTestService(t, f)
		if _, err := s.Start(context.Background(), StartParams{Text: "hello", Untitled: true}); err != nil {
			t.Fatal(err)
		}
		if got, set := f.sends[0]["config_dir"]; set {
			t.Fatalf("Persona's own profile is the node's default, nothing to send: %v", got)
		}
	})
}

// The spare process waits for the next new conversation, which adopts it only in the same profile
// (node/assistant_spare.go): it is warmed there, and without it on a node too old for config_dir.
func TestWarmSpareStartsInTheMainChatsProfile(t *testing.T) {
	for _, older := range []bool{false, true} {
		f := newFakeHub().withMachine()
		f.settings = &Settings{MachineID: "server"}
		f.refuseConfigDir = older
		s := newTestService(t, f)
		setModel(t, s, "assistant", ModelBinding{ConfigDir: models.AssistantConfigDirLegacy})
		s.warm("")
		var warms []map[string]any
		f.mu.Lock()
		for _, c := range f.calls {
			if c.Method == DeviceAssistantWarm {
				var p map[string]any
				_ = json.Unmarshal(c.Params, &p)
				warms = append(warms, p)
			}
		}
		f.mu.Unlock()
		if len(warms) == 0 {
			t.Fatalf("older=%v: not warmed", older)
		}
		last := warms[len(warms)-1]
		if want := any(models.AssistantConfigDirLegacy); older && last["config_dir"] != nil || !older && last["config_dir"] != want {
			t.Fatalf("older=%v: warmed %v", older, warms)
		}
	}
}

// The spare on a launcher whose agent the hub cannot tell is asked for in the main chat's profile: the node refuses one
// for another agent than Claude Code before starting anything, and the spare is warmed again without it (#6884).
func TestWarmSpareOnALauncherTheHubCannotTell(t *testing.T) {
	f := newFakeHub().withMachine()
	f.settings = &Settings{MachineID: "server", Launcher: "codex-work"}
	f.launcherList = nil
	s := newTestService(t, f)
	setModel(t, s, "assistant", ModelBinding{ConfigDir: models.AssistantConfigDirLegacy})
	s.warm("")
	var warms []any // config_dir of every assistant.warm, refused or not
	f.mu.Lock()
	for _, c := range f.calls {
		if c.Method == DeviceAssistantWarm {
			var p map[string]any
			_ = json.Unmarshal(c.Params, &p)
			warms = append(warms, p["config_dir"])
		}
	}
	f.mu.Unlock()
	if want := []any{models.AssistantConfigDirLegacy, nil}; !slices.Equal(warms, want) {
		t.Fatalf("warmed in %v, want %v", warms, want)
	}
}

// After /clear the next main conversation starts on the carried pick, in the main chat's profile (startMain, startOn).
// The spare is warmed for that start as it runs: the same launcher, fingerprint and profile, or the start never adopts
// it (node/assistant_spare.go). A carried Codex pick has no profile to warm in; a node too old for config_dir gets
// both without it.
func TestWarmSpareForACarriedPickStartsInTheMainChatsProfile(t *testing.T) {
	for _, tc := range []struct {
		pick  string
		older bool
		want  any // nil: not sent
	}{
		{`{"launcher":"claude","model":"opus"}`, false, models.AssistantConfigDirLegacy},
		{`{"launcher":"claude","model":"opus"}`, true, nil},
		{`{"launcher":"cx","model":"gpt-5"}`, false, nil},
	} {
		ctx := context.Background()
		s, f := pickFixture(t)
		f.refuseConfigDir = tc.older
		setModel(t, s, "assistant", ModelBinding{Provider: "launcher.gw", ConfigDir: models.AssistantConfigDirLegacy})
		if r := putPick(t, s, "main", tc.pick); r.Code != 200 {
			t.Fatal(r.Body.String())
		}
		if _, err := s.clearMain(ctx, ""); err != nil {
			t.Fatal(err)
		}
		s.warm("")
		var warm map[string]any
		f.mu.Lock()
		for _, c := range f.calls {
			if c.Method == DeviceAssistantWarm {
				warm = nil
				_ = json.Unmarshal(c.Params, &warm)
			}
		}
		f.mu.Unlock()
		if warm == nil {
			t.Fatalf("%s older=%v: not warmed", tc.pick, tc.older)
		}
		if code, sess := startConv(t, s, `{"prompt":"hi","main":true}`); code != 200 {
			t.Fatalf("%s older=%v: start %d %+v", tc.pick, tc.older, code, sess)
		}
		start := f.lastSend(t)
		if start["config_dir"] != tc.want {
			t.Fatalf("%s older=%v: started in %v, want %v", tc.pick, tc.older, start["config_dir"], tc.want)
		}
		for _, k := range []string{"launcher", "model_fingerprint", "config_dir"} {
			if warm[k] != start[k] {
				t.Fatalf("%s older=%v: %s warmed %v, started %v", tc.pick, tc.older, k, warm[k], start[k])
			}
		}
	}
}
