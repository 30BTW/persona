//go:build !assistant_shard || assistant_launcher

package assistant

import (
	"context"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/webbundlereview"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A launcher whose agy runs on remote agents (proto.Launcher.RemoteAgent) is never picked in place of another: it runs
// only when someone picks it.
func TestLauncherReplacementSkipsRemoteAgentLaunchers(t *testing.T) {
	remote := proto.Launcher{Name: "agy-remote-cli", Agent: "agy", Source: "zshrc", DisplayName: "Antigravity CLI (remote)", RemoteAgent: true}
	wrapper := proto.Launcher{Name: "agy-research", Agent: "agy", Source: "path", RemoteAgent: true}
	local := proto.Launcher{Name: "agy", Agent: "agy", Source: "zshrc", DisplayName: "Antigravity CLI"}
	if got := models.LauncherInsteadForFamily(Device{}, []proto.Launcher{remote, wrapper, local}, "agy"); got != "agy" {
		t.Fatalf("replacement = %q, want the local agy", got)
	}
	if got := models.LauncherInsteadForFamily(Device{}, []proto.Launcher{remote, wrapper}, "agy"); got != "claude" {
		t.Fatalf("replacement = %q, want no remote launcher", got)
	}
}

// The launcher list never offers a remote-agent launcher for model requests: the node refuses them there. (Like any
// discovered agy wrapper, the row is shown only once the user turns it on; the test turns everything on.)
func TestLauncherViewsKeepRemoteAgentOutOfModelRuns(t *testing.T) {
	s, _ := discoveredTestService(t)
	s.models().AllowAllDiscovered(true)
	zshrc := []models.ZshrcLaunchers{{MachineID: "box-a", Launchers: []proto.Launcher{
		{Name: "agy", Source: "zshrc", Agent: "agy", DisplayName: "Antigravity CLI"},
		{Name: "agy-remote-cli", Source: "zshrc", Agent: "agy", DisplayName: "Antigravity CLI (remote)", RemoteAgent: true},
	}}}
	seen := map[string]bool{}
	for _, v := range s.models().LauncherViewsFrom(t.Context(), zshrc, s.models().StoredLaunchers(t.Context())) {
		seen[v.Name] = true
		if want := v.Name == "agy"; (len(v.ModelRunMachines) > 0) != want {
			t.Errorf("%s model-run machines = %v, want any: %v", v.Name, v.ModelRunMachines, want)
		}
	}
	if !seen["agy"] || !seen["agy-remote-cli"] {
		t.Fatalf("views = %v", seen)
	}
}

type webBundleReviewCatalogFleet struct{ webbundlereview.Fleet }

func (webBundleReviewCatalogFleet) Summary(id string) (devices.Summary, bool) {
	return devices.Summary{ID: id, Online: true, WebBundleReviewModels: true}, id == "server"
}

func (webBundleReviewCatalogFleet) ConnectedNodeIDs() []string { return []string{"server"} }

func (webBundleReviewCatalogFleet) PendingMachineIDs(context.Context) ([]string, error) {
	return nil, nil
}

func TestWebBundleReviewCatalogSkipsRuntimeNamedClaude(t *testing.T) {
	for _, tc := range []struct {
		source   string
		provider string
	}{
		{source: "builtin", provider: "launcher.claude"},
		{source: "paseo", provider: "launcher.codex"},
	} {
		t.Run(tc.source, func(t *testing.T) {
			f := newFakeHub().withMachine()
			f.devices = []Device{{ID: "server", Online: true, Reachable: true, ClaudeVersion: "2.1.0"}}
			f.zshrc = map[string][]proto.Launcher{"server": {
				{Name: "claude", Agent: "claude", Source: tc.source},
				{Name: "codex", Agent: "codex", Source: "zshrc"},
			}}
			s := newTestService(t, f)
			ctx := t.Context()
			if err := s.store().PutSetting(ctx, "model_config.assistant", models.ModelRecord{
				Revision: 1, Binding: ModelBinding{Provider: "launcher.claude"},
			}); err != nil {
				t.Fatal(err)
			}
			options := s.models().WebBundleReviewCatalog(ctx, webBundleReviewCatalogFleet{}).Options()
			if i := slices.IndexFunc(options, func(o extwire.WebBundleReviewOption) bool { return o.Default }); i == -1 || options[i].Provider != tc.provider {
				t.Fatalf("reviewer options = %+v, want %s as default", options, tc.provider)
			}
			if tc.source != "builtin" && slices.ContainsFunc(options, func(o extwire.WebBundleReviewOption) bool { return o.Provider == "launcher.claude" }) {
				t.Fatalf("runtime-backed Claude offered as an isolated reviewer: %+v", options)
			}
		})
	}
}
