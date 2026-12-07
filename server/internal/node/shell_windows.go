package node

import (
	"os"
	"os/exec"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/osproc"
)

// Windows launchers use PowerShell and Go native argument quoting.
func msysCmdLine(*exec.Cmd) {}

// loginShellProgram selects the same verified PowerShell 7 installation used by
// Windows launcher, model and terminal paths. Explicit invalid configuration fails.
func loginShellProgram() string                            { path, _ := windowsPowerShell(); return path }
func windowsLoginShell() (string, error)                   { return windowsPowerShell() }
func checkedClassicPowerShell(path string) (string, error) { return checkedPowerShell(path) }

func codexStartShellProgram() string { return loginShellProgram() }

// shellFlag is the command mode for a PowerShell script. Profiles remain enabled.
func shellFlag(string) string { return "-Command" }

// PERSONA_PWSH is an explicit executable override. Herdr's configured PowerShell
// comes next so service and interactive launches use the same installation.
func windowsPowerShell() (string, error) {
	home, _ := os.UserHomeDir()
	return osproc.PowerShell(herdr.TerminalDefaultShell(home))
}

func checkedPowerShell(path string) (string, error) {
	return osproc.CheckPowerShell(path)
}
