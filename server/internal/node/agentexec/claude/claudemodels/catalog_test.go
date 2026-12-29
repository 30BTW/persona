package claudemodels_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/claudemodels"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

// managedNode has one managed launcher. Its CLI answers only once the launcher's gateway was asked too.
type managedNode struct {
	t       *testing.T
	gateway string
}

func (managedNode) Launcher(name string) string               { return name }
func (managedNode) Direct(string) bool                        { return true }
func (managedNode) ErrorDetail(...string) string              { return "" }
func (managedNode) OwnConfig(string) bool                     { return false }
func (managedNode) Home() string                              { return "" }
func (managedNode) UserChoice() (string, string)              { return "", "" }
func (managedNode) PassesModel(context.Context, string) error { return nil }

func (n managedNode) Command(ctx context.Context, c agentexec.CatalogCommand) (*exec.Cmd, error) {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", `read -r ask; until [ -e "$1" ]; do sleep 0.01; done; printf '%s\n' "$2"; sleep 60`, "sh", n.gateway,
		`{"type":"control_response","response":{"subtype":"success","request_id":"persona-models","response":{"models":[{"value":"fable","resolvedModel":"claude-fable-5-2","displayName":"Fable"}]}}}`)
	cmd.Dir = c.Dir
	osproc.KillGroupOnCancel(cmd)
	return cmd, nil
}

func (managedNode) Managed(name string) (proto.ManagedLauncher, bool) {
	return proto.ManagedLauncher{Name: name, BaseURL: "https://gateway.example.com"}, true
}

func (n managedNode) Run(context.Context, string, bool) (agentexec.LauncherRun, bool) {
	n.t.Error("a managed launcher was looked into like a shell one")
	return agentexec.LauncherRun{}, false
}

func (managedNode) StartSettings(_ context.Context, _, ours, _ string, _ ...string) string {
	return ours
}

func (managedNode) OwnSettings(context.Context, string) (string, string, bool) { return "", "", true }

func (managedNode) SettingsFile(string, string) ([]byte, error) { return nil, os.ErrNotExist }

func (n managedNode) GatewayModels(context.Context, proto.ManagedLauncher) []proto.AgentModel {
	if err := os.WriteFile(n.gateway, nil, 0o600); err != nil {
		n.t.Error(err)
	}
	return []proto.AgentModel{{ID: "gateway-model"}}
}

// The CLI and the gateway share one deadline, so they are asked at once; a managed launcher's own tiers stay.
func TestManagedListAsksTheGatewayMeanwhile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh")
	}
	n := managedNode{t: t, gateway: filepath.Join(t.TempDir(), "asked")}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	got, err := claudemodels.NewCatalog(n, n, n).Models(ctx, agentexec.CatalogAsk{Launcher: "gw"})
	if err != nil || len(got.Models.Models) != 2 || got.Models.Models[0].ID != "fable" || got.Models.Models[1].ID != "gateway-model" {
		t.Fatalf("got %+v, %v", got.Models.Models, err)
	}
}
