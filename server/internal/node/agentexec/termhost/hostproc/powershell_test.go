package hostproc

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestPowerShellQuote(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"empty", "", "''"},
		{"plain", "plain", "'plain'"},
		{"spaces", `C:\a path\start.sh`, "'C:\\a path\\start.sh'"},
		{"apostrophe", `C:\O'Brien\start.sh`, "'C:\\O''Brien\\start.sh'"},
		{"smart quotes", `C:\‘’‚‛“”\start.sh`, "'C:\\‘‘’’‚‚‛‛“”\\start.sh'"},
		{"dollar", `$HOME\start.sh`, "'$HOME\\start.sh'"},
		{"backtick", "`HOME\\start.sh", "'`HOME\\start.sh'"},
		{"operators", `a&b;c`, "'a&b;c'"},
		{"non-ASCII", `雪😀`, "'雪😀'"},
		{"UNC", `\\server\share\start.sh`, "'\\\\server\\share\\start.sh'"},
		{"drive root", `C:\`, "'C:\\'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := PowerShellQuote(tc.in); got != tc.want {
				t.Fatalf("PowerShellQuote(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestWindowsPaneShellPolicies(t *testing.T) {
	if got := WindowsPaneShellDecision(true, "pwsh.exe", nil, ""); !reflect.DeepEqual(got, []string{WindowsPowerShellPane}) || !PowerShellPane(got...) {
		t.Fatalf("pwsh decision = %q", got)
	}
	if err := WindowsPaneShellError(WindowsPowerShellPane); err != nil {
		t.Fatalf("pwsh should be allowed: %v", err)
	}
	for _, shell := range []string{"bash.exe", "cmd.exe", "powershell.exe", "unknown.exe"} {
		if err := WindowsPaneShellError(WindowsPaneShellDecision(true, shell, nil, "")...); err == nil {
			t.Errorf("accepted %s", shell)
		}
	}
	if got := WindowsPaneShellDecision(true, "", []string{"powershell.exe", "cmd.exe"}, ""); !reflect.DeepEqual(got, []string{WindowsCmdPane}) {
		t.Fatalf("foreground cmd decision = %q", got)
	}
	if got := WindowsAdoptedPaneShells([]string{"bash.exe", "pwsh.exe"}); !PowerShellPane(got...) {
		t.Fatalf("adopted pwsh = %q", got)
	}
	if got := PowerShellStartLine("", `C:\node dir\start.ps1`, "anchor'1"); got != `& 'C:\node dir\start.ps1'; $null = 'anchor''1'` {
		t.Fatalf("PowerShellStartLine = %q", got)
	}
}

func TestPowerShellCommandBuilders(t *testing.T) {
	env := PowerShellManagedEnvironment([]string{"A=1", "B=two=2", "BROKEN"})
	if !strings.HasPrefix(env, "PERSONA_PWSH_RESTORE_ENV=") || !strings.Contains(env, `"A":"1"`) || !strings.Contains(env, `"B":"two=2"`) {
		t.Fatalf("PowerShellManagedEnvironment = %q", env)
	}
	scriptPath := filepath.Join(t.TempDir(), "start-1.ps1")
	script := PowerShellStartScript(scriptPath, "claude --version", "# prelude\n", []string{"FOO"})
	for _, want := range []string{"Remove-Item -LiteralPath " + PowerShellQuote(scriptPath) + " -Force", "'FOO'", "'PERSONA_HOME'", "__PERSONA_START_EXIT__:start-1.ps1:"} {
		if !strings.Contains(script, want) {
			t.Errorf("PowerShellStartScript missing %q", want)
		}
	}
	proc := PowerShellProcessScript("claude --version")
	if !strings.Contains(proc, powerShellRestoreManagedEnv) || !strings.Contains(proc, "exit $LASTEXITCODE") {
		t.Fatalf("PowerShellProcessScript = %q", proc)
	}
	probe := PowerShellProbeScript("claude", []string{"--version"})
	if !strings.Contains(probe, "function claude { __persona_report 'claude' $args }") || !strings.Contains(probe, "Get-Command -Name 'claude'") {
		t.Fatalf("PowerShellProbeScript = %q", probe)
	}
	home := filepath.Join(t.TempDir(), "Home")
	assistant := filepath.Join(home, ".persona", "assistant")
	if got := ClaudeHomeStartDirectory("windows", "claude", home, home, assistant); got != assistant {
		t.Fatalf("ClaudeHomeStartDirectory(windows, claude, home) = %q, want %q", got, assistant)
	}
	if got := ClaudeHomeStartDirectory("linux", "claude", home, home, assistant); got != home {
		t.Fatalf("ClaudeHomeStartDirectory(linux, claude, home) = %q, want %q", got, home)
	}
	if err := WindowsClassicTerminalGuard(context.Background(), "bash.exe", nil, nil); err == nil {
		t.Fatal("guard accepted relative/non-pwsh shell")
	}
	reloads := 0
	absPwsh := filepath.Join(t.TempDir(), "pwsh.exe")
	if err := WindowsClassicTerminalGuard(context.Background(), absPwsh,
		func(p string) (string, error) { return p, nil },
		func(context.Context) error { reloads++; return nil }); err != nil || reloads != 1 {
		t.Fatalf("guard valid pwsh: err=%v reloads=%d", err, reloads)
	}
	wantErr := errors.New("reload failed")
	if err := WindowsClassicTerminalGuard(context.Background(), absPwsh,
		func(p string) (string, error) { return p, nil },
		func(context.Context) error { return wantErr }); !errors.Is(err, wantErr) {
		t.Fatalf("guard reload error = %v, want %v", err, wantErr)
	}
}

func TestLocalUnsetByOS(t *testing.T) {
	for _, tc := range []struct {
		name string
		goos string
		want string
	}{
		{"windows", "windows", "Remove-Item -LiteralPath 'Env:CLAUDE_CONFIG_DIR' -ErrorAction SilentlyContinue; claude"},
		{"linux", "linux", "unset CLAUDE_CONFIG_DIR; claude"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := localUnsetForOS(tc.goos, "CLAUDE_CONFIG_DIR", "claude"); got != tc.want {
				t.Fatalf("localUnsetForOS(%q, %q, %q) = %q, want %q", tc.goos, "CLAUDE_CONFIG_DIR", "claude", got, tc.want)
			}
		})
	}
}

func TestPowerShellRestoreNullUnsetsEnvironmentVariables(t *testing.T) {
	script := PowerShellStartScript(filepath.Join(t.TempDir(), "start-1.ps1"), "claude --version", "", []string{"FOO"})
	for _, tc := range []struct {
		name string
		text string
		want string
	}{
		{
			name: "PowerShellStartScript",
			text: script,
			want: "if ($null -eq $personaSavedEnvironment[$personaKey]) { Remove-Item -LiteralPath ('Env:' + $personaKey) -ErrorAction SilentlyContinue } else { [Environment]::SetEnvironmentVariable($personaKey, $personaSavedEnvironment[$personaKey], 'Process') }",
		},
		{
			name: "powerShellRestoreManagedEnv",
			text: powerShellRestoreManagedEnv,
			want: "if ($null -eq $personaRestore[$personaKey]) { Remove-Item -LiteralPath ('Env:' + $personaKey) -ErrorAction SilentlyContinue } else { [Environment]::SetEnvironmentVariable($personaKey, $personaRestore[$personaKey], 'Process') }",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(tc.text, tc.want) {
				t.Fatalf("%s missing %q in %q", tc.name, tc.want, tc.text)
			}
		})
	}
}

func TestPowerShellLocalUnsetChildProcessEnvironment(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows PowerShell test")
	}
	pwsh, err := exec.LookPath("pwsh")
	if err != nil {
		t.Skip("pwsh not installed")
	}
	const key = "CLAUDE_CONFIG_DIR"
	checkScript := LocalUnset(key, "if ([Environment]::GetEnvironmentVariables().Contains('"+key+"')) { [Console]::Out.WriteLine('PRESENT'); exit 2 } else { [Console]::Out.WriteLine('ABSENT') }")
	baseEnv := make([]string, 0, len(os.Environ()))
	for _, entry := range os.Environ() {
		name, _, ok := strings.Cut(entry, "=")
		if ok && strings.EqualFold(name, key) {
			continue
		}
		baseEnv = append(baseEnv, entry)
	}
	for _, tc := range []struct {
		name string
		env  []string
	}{
		{"initially_unset", baseEnv},
		{"initially_set", append(append([]string(nil), baseEnv...), key+"=persona-test-original")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(pwsh, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", checkScript)
			cmd.Env = tc.env
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("pwsh exited with error: %v\noutput: %s", err, string(out))
			}
			if got := strings.TrimSpace(string(out)); got != "ABSENT" {
				t.Fatalf("expected %s to be absent after LocalUnset, got %q", key, got)
			}
		})
	}
}
