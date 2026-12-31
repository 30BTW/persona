package codexstart

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

func TestCodexShellRestoresAssistantBinAfterStartupFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script")
	}
	script := CodexShell("codex", "app-server")
	if !strings.Contains(script, `if [[ -n "${PERSONA_ASSISTANT_BIN:-}" ]]; then`) ||
		!strings.Contains(script, `export PATH="$PERSONA_ASSISTANT_BIN${PATH:+:$PATH}"`) {
		t.Fatalf("Codex shell does not restore the assistant bin:\n%s", script)
	}
}

func TestPowerShellAssistantRestoresPathBeforeModelRouting(t *testing.T) {
	if !strings.Contains(PowerShellAssistantPathPrelude, `$env:PATH = "$env:PERSONA_ASSISTANT_BIN;$env:PATH"`) ||
		!strings.HasPrefix(PowerShellCodexPrelude, PowerShellAssistantPathPrelude) ||
		strings.Contains(PowerShellAssistantPathPrelude, "function codex") {
		t.Fatal("custom and managed launchers must restore PATH independently of model routing")
	}
}

func TestCodexShellZsh(t *testing.T) {
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("zsh is not installed")
	}
	for _, tt := range []struct {
		name, rc, launcher string
		flags              []string
		mark               string
	}{
		{name: "plain", launcher: "codex"},
		{name: "command", launcher: "command codex -m test-model", flags: []string{"-m", "test-model"}},
		{name: "codex alias", rc: "alias codex='command codex --no-alt-screen'\n", launcher: "codex", flags: []string{"--no-alt-screen"}},
		{name: "launcher alias", rc: "alias cx='command codex -m test-model'\n", launcher: "cx", flags: []string{"-m", "test-model"}},
		{name: "launcher function", rc: "cx() { export LAUNCH_MARK=from-function; command codex -m 'model with spaces'; }\n", launcher: "cx", flags: []string{"-m", "model with spaces"}, mark: "from-function"},
		{name: "codex function", rc: "codex() { export LAUNCH_MARK=from-codex-function; command codex -m 'model with spaces'; }\n", launcher: "codex", flags: []string{"-m", "model with spaces"}, mark: "from-codex-function"},
		{name: "codex function inline environment", rc: "codex() { LAUNCH_MARK=inline-proxy command codex -m 'model with spaces' \"$@\"; }\n", launcher: "codex", flags: []string{"-m", "model with spaces"}, mark: "inline-proxy"},
		{name: "codex function subshell exec resolved path", rc: "codex() {\n  local real=\"$HOME/alt/codex\"\n  [[ -x \"$real\" ]] || real=\"$(command -v codex)\"\n  (\n    export LAUNCH_MARK=from-subshell-exec\n    exec \"$real\" \"$@\"\n  )\n}\n", launcher: "codex", mark: "from-subshell-exec"},
		{name: "codex function subshell exec resolved path with extra flags", rc: "codex() {\n  local real=\"$HOME/alt/codex\"\n  [[ -x \"$real\" ]] || real=\"$(command -v codex)\"\n  (\n    export LAUNCH_MARK=from-subshell-flags\n    exec \"$real\" -m 'model with spaces' \"$@\"\n  )\n}\n", launcher: "codex", flags: []string{"-m", "model with spaces"}, mark: "from-subshell-flags"},
		{name: "codex function subshell exec command-v fallback", rc: "codex() {\n  local real=\"$HOME/missing/codex\"\n  [[ -x \"$real\" ]] || real=\"$(command -v codex)\"\n  (\n    export LAUNCH_MARK=from-command-v\n    exec \"$real\" \"$@\"\n  )\n}\n", launcher: "codex", mark: "from-command-v"},
		{name: "codex function direct path call", rc: "codex() {\n  local real=\"$HOME/alt/codex\"\n  export LAUNCH_MARK=from-direct-path\n  \"$real\" -m 'model with spaces' \"$@\"\n}\n", launcher: "codex", flags: []string{"-m", "model with spaces"}, mark: "from-direct-path"},
		{name: "launcher function calling custom codex function", rc: "codex() {\n  local real=\"$HOME/alt/codex\"\n  (\n    export LAUNCH_MARK=from-nested-codex\n    exec \"$real\" \"$@\"\n  )\n}\ncx() { codex -m 'model with spaces'; }\n", launcher: "cx", flags: []string{"-m", "model with spaces"}, mark: "from-nested-codex"},
		{name: "function with codex alias", rc: "alias codex='command codex --no-alt-screen'\ncx() { export LAUNCH_MARK=from-function; command codex -m test-model; }\n", launcher: "cx", flags: []string{"-m", "test-model"}, mark: "from-function"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			bin := filepath.Join(home, "bin")
			alt := filepath.Join(home, "alt")
			if err := os.Mkdir(bin, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(alt, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte(tt.rc), 0o600); err != nil {
				t.Fatal(err)
			}
			// Print NUL-delimited values so spaces and empty arguments remain observable.
			fake := "#!/bin/sh\nprintf '%s\\0' \"${LAUNCH_MARK-}\" \"$@\"\n"
			fakeexe.WriteMode(t, filepath.Join(bin, "codex"), fake, 0o700)
			fakeexe.WriteMode(t, filepath.Join(alt, "codex"), fake, 0o700)
			// Only a guard against a hang: on macOS the first run of the fresh fake codex waits for the system's checks,
			// up to 10 s while go test ./... links its test binaries (#2307).
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			args := []string{"-c", "model_provider=\"test provider\"", ""}
			cmd := exec.CommandContext(ctx, zsh, append([]string{"-ic", CodexShell(tt.launcher, "app-server"), "persona"}, args...)...)
			cmd.Env = []string{"HOME=" + home, "ZDOTDIR=" + home, "PATH=" + bin + ":/usr/bin:/bin"}
			out, err := cmd.Output()
			if err != nil {
				if exit, ok := err.(*exec.ExitError); ok {
					t.Fatalf("launcher failed: %v: %s", err, exit.Stderr)
				}
				t.Fatal(err)
			}
			want := append([]string{tt.mark}, tt.flags...)
			want = append(want, "app-server")
			want = append(want, args...)
			got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("arguments = %q, want %q", got, want)
			}
		})
	}
}

func TestCodexShellBashFallback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the codex launcher in a bash login shell")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not installed")
	}
	home := t.TempDir()
	bin := filepath.Join(home, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	fake := "#!/bin/sh\nprintf '%s\\0' \"$@\"\n"
	fakeexe.WriteMode(t, filepath.Join(bin, "codex"), fake, 0o700)
	for _, tt := range []struct {
		name, launcher string
		flags          []string
	}{
		{name: "plain", launcher: "codex"},
		{name: "command", launcher: "command codex -m 'model with spaces'", flags: []string{"-m", "model with spaces"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			args := []string{"-c", "model_provider=\"test provider\"", ""}
			cmd := exec.CommandContext(ctx, bash, append([]string{"--noprofile", "--norc", "-c", CodexShell(tt.launcher, "app-server"), "persona"}, args...)...)
			cmd.Env = []string{"HOME=" + home, "PATH=" + bin + ":/usr/bin:/bin"}
			// Include stderr so a zsh-only syntax diagnostic cannot pass with a successful exit.
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("launcher failed: %v: %s", err, out)
			}
			want := append(append([]string{}, tt.flags...), "app-server")
			want = append(want, args...)
			got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("arguments = %q, want %q", got, want)
			}
		})
	}
}

func TestCodexShellBashCustomCodexFunction(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the codex launcher in a bash shell")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not installed")
	}
	for _, tt := range []struct {
		name, rc, launcher string
		flags              []string
		mark               string
	}{
		{
			name: "subshell exec resolved path",
			rc: "codex() {\n" +
				"  local real=\"$HOME/alt/codex\"\n" +
				"  [[ -x \"$real\" ]] || real=\"$(command -v codex)\"\n" +
				"  (\n" +
				"    export LAUNCH_MARK=bash-subshell-exec\n" +
				"    exec \"$real\" \"$@\"\n" +
				"  )\n" +
				"}\n",
			launcher: "codex",
			mark:     "bash-subshell-exec",
		},
		{
			name: "subshell exec command-v fallback",
			rc: "codex() {\n" +
				"  local real=\"$HOME/missing/codex\"\n" +
				"  [[ -x \"$real\" ]] || real=\"$(command -v codex)\"\n" +
				"  (\n" +
				"    export LAUNCH_MARK=bash-command-v\n" +
				"    exec \"$real\" -m 'model with spaces' \"$@\"\n" +
				"  )\n" +
				"}\n",
			launcher: "codex",
			flags:    []string{"-m", "model with spaces"},
			mark:     "bash-command-v",
		},
		{
			name:     "command codex with args",
			rc:       "codex() { LAUNCH_MARK=bash-command command codex -m 'model with spaces' \"$@\"; }\n",
			launcher: "codex",
			flags:    []string{"-m", "model with spaces"},
			mark:     "bash-command",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			bin := filepath.Join(home, "bin")
			alt := filepath.Join(home, "alt")
			if err := os.Mkdir(bin, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(alt, 0o700); err != nil {
				t.Fatal(err)
			}
			fake := "#!/bin/sh\nprintf '%s\\0' \"${LAUNCH_MARK-}\" \"$@\"\n"
			fakeexe.WriteMode(t, filepath.Join(bin, "codex"), fake, 0o700)
			fakeexe.WriteMode(t, filepath.Join(alt, "codex"), fake, 0o700)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			args := []string{"-c", "model_provider=\"test provider\"", ""}
			script := tt.rc + "\n" + CodexShell(tt.launcher, "app-server")
			cmd := exec.CommandContext(ctx, bash, append([]string{"--noprofile", "--norc", "-c", script, "persona"}, args...)...)
			cmd.Env = []string{"HOME=" + home, "PATH=" + bin + ":/usr/bin:/bin"}
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("launcher failed: %v: %s", err, out)
			}
			want := append([]string{tt.mark}, tt.flags...)
			want = append(want, "app-server")
			want = append(want, args...)
			got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("arguments = %q, want %q", got, want)
			}
		})
	}
}

func TestCodexShellModelSourceAndEmptySub(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script")
	}
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("zsh is not installed")
	}
	t.Run("custom codex exec routes through PERSONA_MODEL_SOURCE_BIN without duplicate tail", func(t *testing.T) {
		home := t.TempDir()
		bin := filepath.Join(home, "bin")
		alt := filepath.Join(home, "alt")
		if err := os.Mkdir(bin, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(alt, 0o700); err != nil {
			t.Fatal(err)
		}
		outPath := filepath.Join(home, "seen")
		helper := filepath.Join(home, "helper")
		fakeexe.WriteMode(t, helper, "#!/bin/sh\nprintf '%s\\0' \"$http_proxy\" \"$@\" > \"$SOURCE_OUT\"\n", 0o700)
		fakeexe.WriteMode(t, filepath.Join(alt, "codex"), "#!/bin/sh\nexit 99\n", 0o700)
		rc := "codex() {\n" +
			"  local real=\"$HOME/alt/codex\"\n" +
			"  [[ -x \"$real\" ]] || real=\"$(command -v codex)\"\n" +
			"  (\n" +
			"    export http_proxy=\"http://127.0.0.1:18080\"\n" +
			"    exec \"$real\" -m proxy-model \"$@\"\n" +
			"  )\n" +
			"}\n"
		if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte(rc), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, zsh, "-ic", CodexShell("codex", "app-server"), "persona", "-c", "features.memories=false")
		cmd.Env = []string{
			"HOME=" + home,
			"ZDOTDIR=" + home,
			"PATH=" + bin + ":/usr/bin:/bin",
			"SOURCE_OUT=" + outPath,
			"PERSONA_MODEL_SOURCE_HOSTS=*.example.com",
			"PERSONA_MODEL_SOURCE_BIN=" + helper,
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("shell failed: %v: %s", err, out)
		}
		raw, err := os.ReadFile(outPath)
		if err != nil {
			t.Fatal(err)
		}
		got := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
		want := []string{"http://127.0.0.1:18080", "model-source", "codex", "-m", "proxy-model", "app-server", "-c", "features.memories=false"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("helper received %q, want %q", got, want)
		}
	})

	t.Run("empty subcommand preserves launcher args through custom codex exec", func(t *testing.T) {
		home := t.TempDir()
		bin := filepath.Join(home, "bin")
		alt := filepath.Join(home, "alt")
		if err := os.Mkdir(bin, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(alt, 0o700); err != nil {
			t.Fatal(err)
		}
		fake := "#!/bin/sh\nprintf '%s\\0' \"${LAUNCH_MARK-}\" \"$@\"\n"
		fakeexe.WriteMode(t, filepath.Join(alt, "codex"), fake, 0o700)
		rc := "codex() {\n" +
			"  local real=\"$HOME/alt/codex\"\n" +
			"  (\n" +
			"    export LAUNCH_MARK=check-proxy\n" +
			"    exec \"$real\" \"$@\"\n" +
			"  )\n" +
			"}\n"
		if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte(rc), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, zsh, "-ic", CodexShell("codex exec --skip-git-repo-check hello", ""), "persona")
		cmd.Env = []string{"HOME=" + home, "ZDOTDIR=" + home, "PATH=" + bin + ":/usr/bin:/bin"}
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("shell failed: %v", err)
		}
		got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
		want := []string{"check-proxy", "exec", "--skip-git-repo-check", "hello"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("arguments = %q, want %q", got, want)
		}
	})

	t.Run("debug models multi-word subcommand through custom codex exec", func(t *testing.T) {
		home := t.TempDir()
		bin := filepath.Join(home, "bin")
		alt := filepath.Join(home, "alt")
		if err := os.Mkdir(bin, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(alt, 0o700); err != nil {
			t.Fatal(err)
		}
		fake := "#!/bin/sh\nprintf '%s\\0' \"${LAUNCH_MARK-}\" \"$@\"\n"
		fakeexe.WriteMode(t, filepath.Join(alt, "codex"), fake, 0o700)
		rc := "codex() {\n" +
			"  local real=\"$HOME/alt/codex\"\n" +
			"  (\n" +
			"    export LAUNCH_MARK=debug-proxy\n" +
			"    exec \"$real\" \"$@\"\n" +
			"  )\n" +
			"}\n"
		if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte(rc), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, zsh, "-ic", CodexShell("codex", "debug models"), "persona")
		cmd.Env = []string{"HOME=" + home, "ZDOTDIR=" + home, "PATH=" + bin + ":/usr/bin:/bin"}
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("shell failed: %v", err)
		}
		got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
		want := []string{"debug-proxy", "debug", "models"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("arguments = %q, want %q", got, want)
		}
	})
}
