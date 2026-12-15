//go:build windows

package node

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/osproc"
)

// The fake herdr's [terminal] default_shell (fakeHerdrTerminalShell) is what lets a Windows start in it open a pane.
// The guard of #23497 stays as it is: the same fixture with the setting unset is refused before herdr is asked for
// anything (#32732).
func TestFakeHerdrTerminalShellIsWhatOpensAWindowsPane(t *testing.T) {
	if _, err := osproc.PowerShell(""); err != nil {
		t.Skipf("no PowerShell 7 to configure: %v", err)
	}
	n, f, home := herdrNode(t)
	if shell := herdr.TerminalDefaultShell(home); !filepath.IsAbs(shell) || windowsShellName(shell) != "pwsh" {
		t.Fatalf("the fake herdr's [terminal] default_shell = %q, want this machine's PowerShell 7", shell)
	}
	h := n.hosts.Get(host.Herdr).(*herdrHost)
	cwd := mkdir(t, filepath.Join(home, "proj"))
	asked := func() bool {
		for _, c := range f.calls() {
			if c.Method == "workspace.create" {
				return true
			}
		}
		return false
	}
	_, _ = h.CreateSpaceEnv(t.Context(), cwd, "work", nil)
	if !asked() {
		t.Fatalf("the fixture's herdr config did not get past the guard: %v", f.calls())
	}
	config := filepath.Join(os.Getenv("APPDATA"), "herdr", "config.toml")
	for _, tc := range []struct{ name, body string }{
		{"no default_shell", "[terminal]\n"},
		{"Windows PowerShell", "[terminal]\ndefault_shell = 'powershell.exe'\n"},
		{"no config file", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.body == "" {
				if err := os.Remove(config); err != nil {
					t.Fatal(err)
				}
			} else {
				writeFile(t, config, tc.body)
			}
			f.reset()
			_, err := h.CreateSpaceEnv(t.Context(), cwd, "work", nil)
			if err == nil || !strings.Contains(err.Error(), "[terminal].default_shell") {
				t.Fatalf("pane creation without the setting: %v", err)
			}
			if asked() {
				t.Fatalf("herdr was asked for a workspace: %v", f.calls())
			}
		})
	}
}
