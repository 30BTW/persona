package probe_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/proto"
)

// probe runs probeScript against testdata/launchers.zsh (zsh, as on the machines).
func probe(t *testing.T, name string) proto.LauncherDetail {
	t.Helper()
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("no zsh")
	}
	defs, err := os.ReadFile("testdata/launchers.zsh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(context.Background(), zsh, "-fc", string(defs)+"\n"+mprobe.Script(name))
	// Nothing from this machine's environment: ParseProbe drops what the shell had already, so a CLAUDE_CODE_EFFORT_LEVEL
	// or ANTHROPIC_BASE_URL exported here with a launcher's value would vanish from its probe.
	cmd.Env = []string{"HOME=" + t.TempDir(), "PATH=/usr/bin:/bin", "USER=tester", "TERM=dumb", "ANTHROPIC_MODEL=from-the-shell"}
	out, _ := cmd.Output()
	p, ok := mprobe.ParseProbe(string(out))
	if !ok {
		t.Fatalf("%s: no probe output:\n%s", name, out)
	}
	return mprobe.LauncherDetail(p)
}

func models(d proto.LauncherDetail) map[string]string {
	m := map[string]string{}
	for _, x := range d.Models {
		m[x.Role] = x.Model
	}
	return m
}

func env(d proto.LauncherDetail, key string) (string, bool) {
	for _, e := range d.Env {
		if e.Key == key {
			return e.Value, true
		}
	}
	return "", false
}

func assertNoSecret(t *testing.T, d proto.LauncherDetail, secret string) {
	t.Helper()
	for _, e := range d.Env {
		if strings.Contains(e.Value, secret) {
			t.Errorf("secret shown in %s", e.Key)
		}
	}
}

func TestProbeHelperWithWindow(t *testing.T) {
	d := probe(t, "cc_proxy")
	if d.Agent != "claude" || d.BaseURL != "https://gw.example.com" || d.Auth != "ANTHROPIC_AUTH_TOKEN" {
		t.Fatalf("%+v", d)
	}
	m := models(d)
	for _, role := range []string{"主模型", "Opus", "Sonnet", "Haiku", "小模型"} {
		if m[role] != "vendor/model-a" {
			t.Errorf("%s = %q", role, m[role])
		}
	}
	if d.ContextWindow != 700000 || d.CompactWindow != 0 || d.Effort != "max" || d.TimeoutMS != 3000000 {
		t.Errorf("window %d compact %d effort %q timeout %d", d.ContextWindow, d.CompactWindow, d.Effort, d.TimeoutMS)
	}
	if !slices.Equal(d.Args, []string{"--teammate-mode", "in-process", "--dangerously-skip-permissions"}) {
		t.Errorf("args %v", d.Args)
	}
	if v, ok := env(d, "CLAUDE_CODE_FORK_SUBAGENT"); !ok || v != "1" {
		t.Errorf("other settings are listed: %v", d.Env)
	}
	if v, _ := env(d, "ANTHROPIC_AUTH_TOKEN"); v != "" {
		t.Errorf("the token's variable is the auth, not a setting shown with its value: %q", v)
	}
	assertNoSecret(t, d, "sk-test-0123456789abcdef")
}

func TestProbeSmallModelAndWindow(t *testing.T) {
	d := probe(t, "cc_proxy2")
	m := models(d)
	if m["主模型"] != "model-b[1m]" || m["小模型"] != "model-b-flash" || m["Haiku"] != "model-b-flash" || m["子 Agent"] != "model-b-flash" {
		t.Errorf("models %v", m)
	}
	if d.ContextWindow != 786432 || d.BaseURL != "https://gw.example.com/v1" {
		t.Errorf("%+v", d)
	}
	assertNoSecret(t, d, "test-0123456789abcdef0123")
}

func TestProbeVariablesAroundAHelper(t *testing.T) {
	d := probe(t, "cc_headers")
	if m := models(d); m["主模型"] != "model-c" || m["子 Agent"] != "model-c" {
		t.Errorf("models %v", m)
	}
	if d.ContextWindow != 1000000 {
		t.Errorf("window %d", d.ContextWindow)
	}
	if v, _ := env(d, "ANTHROPIC_CUSTOM_HEADERS"); v != "x-source: •••" {
		t.Errorf("custom headers %q (%v)", v, d.Env)
	}
}

func TestProbeExportsInASubshell(t *testing.T) {
	d := probe(t, "cc_exports")
	if d.Agent != "claude" || d.BaseURL != "http://127.0.0.1:18000" || d.Auth != "ANTHROPIC_API_KEY" || d.Effort != "high" {
		t.Fatalf("%+v", d)
	}
	m := models(d)
	if m["主模型"] != "vendor/model-d" || m["Fable"] != "vendor/model-d" || m["Haiku"] != "vendor/model-d-mini" ||
		m["小模型"] != "vendor/model-d-mini" || m["子 Agent"] != "vendor/model-d" {
		t.Errorf("models %v", m)
	}
	if d.ContextWindow != 0 {
		t.Errorf("no window set: %d", d.ContextWindow)
	}
	assertNoSecret(t, d, "fake-key-from-file")
}

// `command env … claude` is read like `env … claude`: the command stub used to hand env to the real /usr/bin/env, which
// started the real claude and left the launcher unseen (#5972).
func TestProbeCommandEnv(t *testing.T) {
	d := probe(t, "cc_command_env")
	if d.Agent != "claude" || d.BaseURL != "https://gw.example.com/e" || d.Auth != "ANTHROPIC_AUTH_TOKEN" {
		t.Fatalf("%+v", d)
	}
	if args := strings.Join(d.Args, " "); !strings.Contains(args, "--model vendor/model-e") {
		t.Errorf("its own --model is on the arguments: %q", args)
	}
	assertNoSecret(t, d, "sk-fake-command-env-0123456789")
}

func TestProbeCodex(t *testing.T) {
	d := probe(t, "cx")
	if d.Agent != "codex" || d.BaseURL != "https://gw.example.com/openai" || d.Auth != "OPENAI_API_KEY" {
		t.Fatalf("%+v", d)
	}
	if m := models(d); m["主模型"] != "gpt-x" {
		t.Errorf("codex's -m is its model: %v", m)
	}
	assertNoSecret(t, d, "sk-fake-codex-0123456789")
}

func TestProbeDSH(t *testing.T) {
	// A launcher running DSH is DSH's, not a Claude one tried as claude (the dsh it runs is stubbed, not started).
	if d := probe(t, "ds"); d.Agent != "dsh" {
		t.Fatalf("%+v", d)
	}
}

func TestProbeOfANonLauncher(t *testing.T) {
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("no zsh")
	}
	out, _ := exec.Command(zsh, "-fc", "not_a_launcher() { echo hi }\n"+mprobe.Script("not_a_launcher")).Output()
	if _, ok := mprobe.ParseProbe(string(out)); ok {
		t.Fatal("a function that starts no agent has no probe")
	}
}

func inLoginShell(t *testing.T, shell, defs, script string) string {
	t.Helper()
	path, err := exec.LookPath(shell)
	if err != nil {
		t.Skip("no " + shell)
	}
	dir := t.TempDir()
	rc := map[string]string{"zsh": ".zshrc", "bash": ".bashrc"}[shell]
	if err := os.WriteFile(filepath.Join(dir, rc), []byte(defs), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(context.Background(), path, "-ic", script)
	cmd.Env = []string{"HOME=" + dir, "ZDOTDIR=" + dir, "PATH=/usr/bin:/bin", "USER=tester", "TERM=dumb"}
	out, _ := cmd.Output()
	return string(out)
}

// Machines without zsh run the probe in bash (loginShellProgram), Windows in Git Bash: the harness has to parse there
// too, follow functions and aliases to the agent, and see what they set, or every send that names a model fails
// (#1386).
func TestProbeInBashAndZsh(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the launcher probe in bash and zsh login shells: macOS and Linux only (#32726)")
	}
	for _, shell := range []string{"bash", "zsh"} {
		t.Run(shell, func(t *testing.T) {
			for _, tc := range []struct {
				defs, launcher string
				args           []string
				foo            string
			}{
				{"", "claude", []string{"--model", "m-1"}, ""},
				{`alias claude='claude --verbose'`, "claude", []string{"--verbose", "--model", "m-1"}, ""},
				{`envcc() { env FOO=bar claude --dangerously-skip-permissions "$@"; }`, "envcc",
					[]string{"--dangerously-skip-permissions", "--model", "m-1"}, "bar"},
				{`cmdenvcc() { command env FOO=bar claude --dangerously-skip-permissions "$@"; }`, "cmdenvcc",
					[]string{"--dangerously-skip-permissions", "--model", "m-1"}, "bar"},
				{`alias aliascc='FOO=bar claude --teammate-mode in-process'`, "aliascc",
					[]string{"--teammate-mode", "in-process", "--model", "m-1"}, "bar"},
			} {
				p, ok := mprobe.ParseProbe(inLoginShell(t, shell, tc.defs+"\n", mprobe.Script(tc.launcher, "--model", "m-1")))
				if !ok {
					t.Fatalf("%s: no probe output", tc.launcher)
				}
				if p.Agent != "claude" || !slices.Equal(p.Args, tc.args) || p.Env["FOO"] != tc.foo {
					t.Errorf("%s: agent %q, args %q, FOO %q", tc.launcher, p.Agent, p.Args, p.Env["FOO"])
				}
				if err := modelswitch.ForwardedModel(p.Agent, p.Args, "m-1"); err != nil {
					t.Errorf("%s: %v", tc.launcher, err)
				}
			}
		})
	}
}
