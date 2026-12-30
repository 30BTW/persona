package assistant

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

type deletedOwnerProfileDeps struct {
	home       string
	dir        string
	managed    map[string]proto.ManagedLauncher
	stateDir   string
	transcript string
	refusalErr error
}

func (d deletedOwnerProfileDeps) Home() string                       { return d.home }
func (d deletedOwnerProfileDeps) Dir() string                        { return d.dir }
func (d deletedOwnerProfileDeps) SessionScopeClaude() (string, bool) { return "", false }
func (d deletedOwnerProfileDeps) ManagedLauncher(name string) (proto.ManagedLauncher, bool) {
	l, ok := d.managed[name]
	return l, ok
}
func (d deletedOwnerProfileDeps) GatewayManaged(name string) bool {
	l, ok := d.managed[name]
	return ok && !l.Local
}
func (d deletedOwnerProfileDeps) ReadyLocalLauncher(context.Context, string) error   { return nil }
func (d deletedOwnerProfileDeps) ReadySessionLauncher(context.Context, string) error { return nil }
func (d deletedOwnerProfileDeps) ProviderEnv(l proto.ManagedLauncher, _, _ string, _ bool) map[string]string {
	out := map[string]string{}
	if l.APIKey != "" {
		out["ANTHROPIC_API_KEY"] = l.APIKey
	}
	return out
}
func (d deletedOwnerProfileDeps) LauncherProfileEnv(context.Context, string) (map[string]string, error) {
	return nil, nil
}
func (d deletedOwnerProfileDeps) KeptProbeShell(context.Context, string) (map[string]string, error) {
	return nil, nil
}
func (d deletedOwnerProfileDeps) ClaudeStartDir() (string, bool) { return "", false }
func (d deletedOwnerProfileDeps) StateConfigDir(string) string   { return d.stateDir }
func (d deletedOwnerProfileDeps) NodeLock()                      {}
func (d deletedOwnerProfileDeps) NodeUnlock()                    {}
func (d deletedOwnerProfileDeps) SessionProcess(string) *Process { return nil }
func (d deletedOwnerProfileDeps) HasRunningSubagent(string) bool { return false }
func (d deletedOwnerProfileDeps) TranscriptPath(string) string   { return d.transcript }
func (d deletedOwnerProfileDeps) AssistantConfigPath(selected string) string {
	if selected == "default" {
		return filepath.Join(d.home, ".claude")
	}
	return proto.ExpandHome(selected, d.home)
}
func (d deletedOwnerProfileDeps) AssistantProfilesRoot() string {
	return filepath.Join(d.dir, "profiles")
}
func (d deletedOwnerProfileDeps) PrivateProfile(profile string) bool {
	return filepath.Dir(filepath.Clean(profile)) == filepath.Clean(d.AssistantProfilesRoot())
}
func (d deletedOwnerProfileDeps) ManagedCatalog(owner string) (proto.ManagedLauncher, bool) {
	l, ok := d.managed[owner]
	return l, ok
}
func (d deletedOwnerProfileDeps) SignedInResume(_ context.Context, _, _, selected string) string {
	return selected
}
func (d deletedOwnerProfileDeps) IsOtherShellLauncherProfile(context.Context, string, string, string, func() bool) bool {
	return false
}
func (d deletedOwnerProfileDeps) IsClaudeTranscript(string, string) bool { return true }
func (d deletedOwnerProfileDeps) SameScopePath(a, b string) bool {
	return filepath.Clean(a) == filepath.Clean(b)
}
func (d deletedOwnerProfileDeps) FileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
func (d deletedOwnerProfileDeps) RefusalProfileSwitch(context.Context) error { return d.refusalErr }
func (d deletedOwnerProfileDeps) ReadFirstEntrypoint() EntrypointReader      { return nil }
func (d deletedOwnerProfileDeps) FirstEntrypointReach() int64                { return 0 }

func TestAssistantProfileSelectionDeletedOwnerIsolation(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".persona")
	profileOld := filepath.Join(dir, "profiles", "gw-deleted")
	id := "a5500000-0000-4000-8000-000000000999"
	transcript := filepath.Join(profileOld, "projects", "-assistant", id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, []byte(`{"type":"user"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	errProfileSwitch := errors.New("assistant_launcher_profile_switch")
	deps := deletedOwnerProfileDeps{
		home: home,
		dir:  dir,
		managed: map[string]proto.ManagedLauncher{
			"gw-new": {Name: "gw-new", Kind: "api", API: "messages", BaseURL: "https://gw-new.example", APIKey: "sk-new"},
		},
		stateDir:   profileOld,
		transcript: transcript,
		refusalErr: errProfileSwitch,
	}

	// Clean API-key profile whose owner was deleted can resume on a replacement launcher.
	got, err := AssistantProfileSelection(deps, context.Background(), id, "gw-new", "", true)
	if err != nil || filepath.Clean(got) != filepath.Clean(profileOld) {
		t.Fatalf("clean deleted owner profile: got %q (%v), want %q", got, err, profileOld)
	}

	// OAuth-tainted profile remains isolated even after its owning launcher is deleted from the catalog.
	if err := os.WriteFile(filepath.Join(profileOld, ".credentials.json"), []byte(`{"oauth":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := AssistantProfileSelection(deps, context.Background(), id, "gw-new", "", true); !errors.Is(err, errProfileSwitch) {
		t.Fatalf("oauth-tainted deleted owner profile: got %v, want %v", err, errProfileSwitch)
	}
}
