package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/sandbox"
	"github.com/nwverse/persona/server/internal/i18n"
)

// TestReusedToolsUsableAtStart (#31218): install recorded that an extension reuses the machine's program; a start
// checks it again and, when the program is gone or (in a Linux sandbox) the sandbox does not show it, refuses with the
// owner's words naming the program and the path, in every language. Legacy machine-<name> records migrate into
// machine-tools/ on Load, and clean-restore startups recreate absent machine-tools links automatically.
func TestReusedToolsUsableAtStart(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("tools are links")
	}
	h, _ := extensionTestHub(t)
	ps := h.extensions
	const id, version = "example-tools", "1.0.0"
	machine := filepath.Join(t.TempDir(), "node")
	if err := os.WriteFile(machine, []byte("#!/bin/sh\necho v24.0.0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	machine, _ = filepath.EvalSymlinks(machine)
	legacyDir := filepath.Join(ps.reg.ToolsDir(id), "machine-node")
	bin := filepath.Join(legacyDir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(machine, filepath.Join(bin, "node")); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal([]extension.ResolvedTool{{Name: "node", Version: "24.0.0", Reused: true, Bin: bin, Path: machine}})
	versions := filepath.Join(ps.reg.ToolsDir(id), "versions")
	if err := os.MkdirAll(versions, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(versions, version+".json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	// Load migrates legacy tools/<id>/machine-node into machine-tools/<id>/... and removes the legacy dir.
	if err := ps.reg.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(legacyDir); !os.IsNotExist(err) {
		t.Fatalf("legacy machine-node dir not removed on Load: %v", err)
	}
	old := reusedToolReachable
	t.Cleanup(func() { reusedToolReachable = old })
	reusedToolReachable = sandbox.ToolReachable // a temporary directory is outside the system directories anywhere

	if err := ps.reusedToolsUsable(id, version, false); err != nil {
		t.Fatalf("outside a sandbox the program still runs: %v", err)
	}
	// Clean restore omits extensions/machine-tools/: manager startup recreates the link when the program is usable.
	if err := os.RemoveAll(ps.reg.MachineToolsDir(id)); err != nil {
		t.Fatal(err)
	}
	if err := ps.reusedToolsUsable(id, version, false); err != nil {
		t.Fatalf("clean-restore startup should recreate missing machine-tools link: %v", err)
	}
	tools := ps.reg.Tools(id, version)
	if len(tools) != 1 {
		t.Fatalf("tools = %+v", tools)
	}
	if target, err := os.Readlink(filepath.Join(tools[0].Bin, "node")); err != nil || target != machine {
		t.Fatalf("recreated link = %q (%v), want %q", target, err, machine)
	}
	refused := func(inSandbox bool, key string) {
		t.Helper()
		err := ps.reusedToolsUsable(id, version, inSandbox)
		m, ok := errors.AsType[*i18n.Message](err)
		if !ok || m.Key != key {
			t.Fatalf("want %s, got %v", key, err)
		}
		for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			if text := m.Text(l); !strings.Contains(text, "node") || !strings.Contains(text, machine) || strings.Contains(text, "{") {
				t.Errorf("%s: %q", l, text)
			}
		}
	}
	refused(true, "extension-status.tool_outside_sandbox")
	if err := os.Remove(machine); err != nil {
		t.Fatal(err)
	}
	refused(false, "extension-status.tool_gone")
}
