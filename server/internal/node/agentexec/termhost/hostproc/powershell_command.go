package hostproc

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/osproc"
)

// LocalShellQuote quotes a value for this node's login shell.
func LocalShellQuote(value string) string {
	if runtime.GOOS == "windows" {
		return PowerShellQuote(value)
	}
	return osproc.ShellQuote(value)
}

// LocalShellArgs joins args with leading spaces quoted for the local login shell.
func LocalShellArgs(args []string) string {
	var out strings.Builder
	for _, arg := range args {
		out.WriteByte(' ')
		out.WriteString(LocalShellQuote(arg))
	}
	return out.String()
}

// ShellCLICommand keeps native argument values in literal strings instead of handing PowerShell
// POSIX positional parameters or environment assignments.
func ShellCLICommand(ctx context.Context, shell, command string, args []string, posixFlag func(string) string) *exec.Cmd {
	if runtime.GOOS == "windows" {
		return exec.CommandContext(ctx, shell, "-NoLogo", "-NonInteractive", "-Command", PowerShellProcessScript(command+LocalShellArgs(args)))
	}
	return exec.CommandContext(ctx, shell, append([]string{posixFlag(shell), command + ` "$@"`, "persona"}, args...)...)
}

// powerShellRestoreManagedEnv restores managed process environment variables passed via JSON.
const powerShellRestoreManagedEnv = `if ($env:PERSONA_PWSH_RESTORE_ENV) { $personaRestore = $env:PERSONA_PWSH_RESTORE_ENV | ConvertFrom-Json -AsHashtable; foreach ($personaKey in $personaRestore.Keys) { if ($null -eq $personaRestore[$personaKey]) { Remove-Item -LiteralPath ('Env:' + $personaKey) -ErrorAction SilentlyContinue } else { [Environment]::SetEnvironmentVariable($personaKey, $personaRestore[$personaKey], 'Process') } }; Remove-Item Env:PERSONA_PWSH_RESTORE_ENV }; `

// PowerShellProcessScript wraps command so PowerShell propagates exit codes and stderr cleanly.
func PowerShellProcessScript(command string) string {
	return "$ErrorActionPreference = 'Stop'; $global:LASTEXITCODE = 0; try { " + powerShellRestoreManagedEnv + command +
		"; exit $LASTEXITCODE } catch { [Console]::Error.WriteLine($_.ToString()); exit 1 }"
}

// PowerShellManagedEnvironment encodes KEY=VALUE assignments into PERSONA_PWSH_RESTORE_ENV.
func PowerShellManagedEnvironment(assignments []string) string {
	values := map[string]string{}
	for _, assignment := range assignments {
		key, value, ok := strings.Cut(assignment, "=")
		if ok {
			values[key] = value
		}
	}
	data, _ := json.Marshal(values)
	return "PERSONA_PWSH_RESTORE_ENV=" + string(data)
}

// PowerShellStartScript renders a self-removing PowerShell start file that restores unsetNames
// and prints a completion exit sentinel.
func PowerShellStartScript(path, command, prelude string, unsetNames []string) string {
	names := append(append([]string(nil), unsetNames...), "PERSONA_HOME", "PERSONA_AGENT", "HERDR_AGENT", "CLAUDE_CONFIG_DIR")
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = PowerShellQuote(name)
	}
	return "$ErrorActionPreference = 'Stop'\nRemove-Item -LiteralPath " + PowerShellQuote(path) + " -Force\n" +
		"$personaSavedEnvironment = @{}; foreach ($personaKey in @(" + strings.Join(quoted, ",") + ")) { $personaSavedEnvironment[$personaKey] = [Environment]::GetEnvironmentVariable($personaKey) }\n" +
		"$global:LASTEXITCODE = 0\ntry {\n" + prelude + command +
		"\n} catch { [Console]::Error.WriteLine($_.ToString()); if ($_.Exception -is [System.Management.Automation.CommandNotFoundException]) { [Console]::Error.WriteLine('pwsh: ' + $_.TargetObject + ': command not found') }; $global:LASTEXITCODE = 1 } finally {\n" +
		"foreach ($personaKey in $personaSavedEnvironment.Keys) { if ($null -eq $personaSavedEnvironment[$personaKey]) { Remove-Item -LiteralPath ('Env:' + $personaKey) -ErrorAction SilentlyContinue } else { [Environment]::SetEnvironmentVariable($personaKey, $personaSavedEnvironment[$personaKey], 'Process') } }\n" +
		"[Console]::Out.WriteLine(" + PowerShellQuote("__PERSONA_START_EXIT__:"+filepath.Base(path)+":") + " + $LASTEXITCODE)\n}\n"
}

// LocalEnvironment prepends a single process-scoped environment assignment to command.
func LocalEnvironment(name, value, command string) string {
	if runtime.GOOS == "windows" {
		return "[Environment]::SetEnvironmentVariable(" + PowerShellQuote(name) + ", " + PowerShellQuote(value) + ", 'Process'); " + command
	}
	return name + "=" + osproc.ShellQuote(value) + " " + command
}

// LocalUnset prepends an environment unset statement to command.
func LocalUnset(name, command string) string {
	return localUnsetForOS(runtime.GOOS, name, command)
}

func localUnsetForOS(goos, name, command string) string {
	if goos == "windows" {
		return "Remove-Item -LiteralPath " + PowerShellQuote("Env:"+name) + " -ErrorAction SilentlyContinue; " + command
	}
	return "unset " + name + "; " + command
}

// LocalDirectoryCommand changes directory to dir before running command.
func LocalDirectoryCommand(dir, command string, posixScriptPath func(string) string) string {
	if runtime.GOOS == "windows" {
		return "Set-Location -LiteralPath " + PowerShellQuote(dir) + "; " + command
	}
	return "cd " + posixScriptPath(dir) + " && " + command
}

// LocalCommandPath resolves the path to command in the local shell.
func LocalCommandPath(command string) string {
	if runtime.GOOS == "windows" {
		return "(Get-Command -Name " + PowerShellQuote(command) + " -CommandType Application -ErrorAction Stop | Select-Object -First 1).Source"
	}
	return "command -v " + osproc.ShellQuote(command)
}

// LocalInvocation quotes program for invocation in the local shell.
func LocalInvocation(program string, q func(string) string) string {
	if runtime.GOOS == "windows" {
		return "& " + PowerShellQuote(program)
	}
	return q(program)
}

// LocalCallableCommand succeeds when command is callable in the local shell.
func LocalCallableCommand(command string) string {
	if runtime.GOOS == "windows" {
		return "Get-Command -Name " + PowerShellQuote(command) + " -ErrorAction Stop | Out-Null"
	}
	return "command -v " + osproc.ShellQuote(command) + " >/dev/null"
}

// LocalProgramCommand succeeds when program is a file on PATH (not a shell function or alias).
func LocalProgramCommand(program string) string {
	if runtime.GOOS == "windows" {
		return "Get-Command -CommandType Application -Name " + PowerShellQuote(program) + " -ErrorAction Stop | Out-Null"
	}
	return `sh -c 'command -v "$0" >/dev/null' ` + osproc.ShellQuote(program)
}

// LocalEnvironmentRead prints marker followed by the value of name in the local shell.
func LocalEnvironmentRead(name, marker string) string {
	if runtime.GOOS == "windows" {
		return "[Console]::Out.WriteLine(" + PowerShellQuote(marker) + " + [Environment]::GetEnvironmentVariable(" + PowerShellQuote(name) + "))"
	}
	return "printf '%s\\n' " + osproc.ShellQuote(marker) + "\"$" + name + "\" </dev/null"
}

// LocalClaudeCommand returns the shell command invoking the claude application binary.
func LocalClaudeCommand() string {
	if runtime.GOOS == "windows" {
		return "& (Get-Command claude -CommandType Application -ErrorAction Stop | Select-Object -First 1).Source"
	}
	return "command claude"
}

// WindowsClassicTerminalGuard validates configured PowerShell 7 and reloads classic Herdr before
// opening a Windows terminal pane.
func WindowsClassicTerminalGuard(ctx context.Context, configured string, checkPS func(string) (string, error), reload func(context.Context) error) error {
	if !filepath.IsAbs(configured) || termhost.NormalizeShellName(configured) != "pwsh" {
		return fmt.Errorf("configure Herdr [terminal].default_shell with an absolute PowerShell 7 pwsh.exe path before opening a Windows terminal")
	}
	if _, err := checkPS(configured); err != nil {
		return err
	}
	if err := reload(ctx); err != nil {
		return fmt.Errorf("apply Herdr's PowerShell 7 terminal configuration before creating a pane: %w", err)
	}
	return nil
}

// ClaudeHomeStartDirectory redirects Windows Claude starts from the user's exact home directory
// into the assistant directory.
func ClaudeHomeStartDirectory(goos, agent, cwd, home, assistant string) string {
	if goos != "windows" || agent != "claude" || home == "" || assistant == "" {
		return cwd
	}
	cwdAbs, cwdErr := filepath.Abs(cwd)
	homeAbs, homeErr := filepath.Abs(home)
	if cwdErr == nil && homeErr == nil && strings.EqualFold(filepath.Clean(cwdAbs), filepath.Clean(homeAbs)) {
		return assistant
	}
	return cwd
}

// PowerShellLauncherScript discovers launchers, aliases, and PATH in a PowerShell profile.
const PowerShellLauncherScript = `
[Console]::Out.Write([char]1 + 'persona-launchers-begin' + [char]1)
if (Get-Command _claude_launchers -ErrorAction SilentlyContinue) { _claude_launchers }
[Console]::Out.Write([char]29)
Get-Alias | ForEach-Object { [Console]::Out.Write($_.Name + [char]31 + $_.Definition + [char]31 + [char]30) }
foreach ($personaName in @('codex','traex','omp','pi','cursor-agent','agy')) {
  [Console]::Out.Write([char]29)
  $personaCommand = Get-Command -Name $personaName -ErrorAction SilentlyContinue | Select-Object -First 1
  if ($personaCommand) { [Console]::Out.WriteLine($personaCommand.Source) }
}
[Console]::Out.Write([char]29)
Get-Command -CommandType Function,Alias | ForEach-Object { [Console]::Out.WriteLine($_.Name) }
[Console]::Out.Write([char]29)
[Console]::Out.Write($env:PATH)
[Console]::Out.Write([char]29)
$personaClaude = Get-Command claude -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
if ($personaClaude) { [Console]::Out.Write($personaClaude.Source) }
[Console]::Out.Write([char]1 + 'persona-launchers-end' + [char]1)
`

// PowerShellProbeEnvironment emits the base environment block for PowerShell launcher probes.
const PowerShellProbeEnvironment = `
function __persona_env {
  Get-ChildItem Env: | ForEach-Object { [Console]::Out.Write($_.Name + '=' + $_.Value + [char]0) }
}
[Console]::Out.Write("` + "`n" + `__PERSONA_LAUNCHER_PROBE__ base "); __persona_env; [Console]::Out.WriteLine()
`

// PowerShellProbeScript is probeScript for PowerShell. Stubs are defined before lookup so a
// function takes precedence over an application shim of the same name on PATH.
func PowerShellProbeScript(name string, args []string) string {
	return PowerShellProbeEnvironment + `
function __persona_report($agent, $argv) {
  [Console]::Out.WriteLine('__PERSONA_LAUNCHER_PROBE__ agent ' + $agent)
  foreach ($arg in $argv) { [Console]::Out.WriteLine('__PERSONA_LAUNCHER_PROBE__ arg ' + $arg) }
  [Console]::Out.Write('__PERSONA_LAUNCHER_PROBE__ env '); __persona_env; [Console]::Out.WriteLine()
}
function claude { __persona_report 'claude' $args }
function codex { __persona_report 'codex' $args }
function traex { __persona_report 'traex' $args }
function agy { __persona_report 'agy' $args }
function omp { __persona_report 'omp' $args }
$personaTarget = Get-Command -Name ` + PowerShellQuote(name) + ` -ErrorAction Stop
if ($personaTarget.CommandType -in @('Application','ExternalScript')) {
  [Console]::Out.WriteLine('__PERSONA_LAUNCHER_PROBE__ file ' + $personaTarget.Source)
} else {
  & ` + PowerShellQuote(name) + LocalShellArgs(args) + "\n}"
}
