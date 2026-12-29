package node

import (
	"context"
	"os"
	"os/exec"
	"runtime"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
)

// PowerShell and cross-platform local-shell command builders live in
// agentexec/termhost/hostproc. These thin adapters keep out-of-slice callers
// and the untouched Windows re-exec tests wired without duplicating scripts.

func localShellQuote(value string) string { return hostproc.LocalShellQuote(value) }

func localShellArgs(args []string) string { return hostproc.LocalShellArgs(args) }

func shellCLICommand(ctx context.Context, shell, command string, args []string) *exec.Cmd {
	return hostproc.ShellCLICommand(ctx, shell, command, args, shellFlag)
}

func powerShellProcessScript(command string) string { return hostproc.PowerShellProcessScript(command) }

func powerShellManagedEnvironment(assignments []string) string {
	return hostproc.PowerShellManagedEnvironment(assignments)
}

func powerShellStartScript(path, command, prelude string) string {
	return hostproc.PowerShellStartScript(path, command, prelude, agentUnsetNames())
}

func powerShellCodexCommand(command string, args []string, routeCodex bool) string {
	prelude := codexstart.PowerShellAssistantPathPrelude
	if routeCodex {
		prelude = codexstart.PowerShellCodexPrelude
	}
	return prelude + command + hostproc.LocalShellArgs(args)
}

func localEnvironment(name, value, command string) string {
	return hostproc.LocalEnvironment(name, value, command)
}

func localUnset(name, command string) string { return hostproc.LocalUnset(name, command) }

func localDirectoryCommand(dir, command string) string {
	return hostproc.LocalDirectoryCommand(dir, command, scriptPath)
}

func localCommandPath(command string) string { return hostproc.LocalCommandPath(command) }

func localInvocation(program string, q func(string) string) string {
	return hostproc.LocalInvocation(program, q)
}

func localEnvironmentRead(name, marker string) string {
	return hostproc.LocalEnvironmentRead(name, marker)
}

func localClaudeCommand() string { return hostproc.LocalClaudeCommand() }

func localClaudeVersionCommand() string { return hostproc.LocalClaudeCommand() + " --version" }

// windowsClassicReload is swapped by the untouched Windows re-exec test (powershell7_windows_test.go).
var windowsClassicReload = func(ctx context.Context, client *herdr.Client) error { return client.ReloadConfig(ctx) }

func windowsClassicTerminalGuard(ctx context.Context, client *herdr.Client) error {
	if runtime.GOOS != "windows" {
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	return hostproc.WindowsClassicTerminalGuard(ctx, herdr.TerminalDefaultShell(home), checkedClassicPowerShell, func(ctx context.Context) error {
		return windowsClassicReload(ctx, client)
	})
}

func claudeHomeStartDirectory(goos, agent, cwd, home, assistant string) string {
	return hostproc.ClaudeHomeStartDirectory(goos, agent, cwd, home, assistant)
}
