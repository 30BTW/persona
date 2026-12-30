package node

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

// modelsOf asks agent's source for launcher name's list as launcherModels does, with nothing kept.
func modelsOf(ctx context.Context, n *Node, name, agent string) ([]proto.AgentModel, error) {
	source, _ := n.modelCatalog(agent)
	ask := agentexec.CatalogAsk{Launcher: name}
	if scoped, ok := source.(agentexec.ScopedCatalog); ok {
		ask.Scope = scoped.Scope(ctx, name)
	}
	answer, err := source.Models(ctx, ask)
	return answer.Models.Models, err
}

// modelsCommand is what agent's source runs in dir for launcher name's list.
func modelsCommand(ctx context.Context, n *Node, name, agent, dir string) (*exec.Cmd, error) {
	source, _ := n.modelCatalog(agent)
	command, err := source.(interface {
		Command(ctx context.Context, launcher, dir string) (agentexec.CatalogCommand, error)
	}).Command(ctx, name, dir)
	if err != nil {
		return nil, err
	}
	return catalogShell{n}.Command(ctx, command)
}

// localDefault is what agent's configuration on this computer selects from models.
func localDefault(n *Node, agent, name string, models []proto.AgentModel) *proto.LocalCLIDefault {
	return n.withLocalDefault(context.Background(), name, false, proto.LauncherModels{Agent: agent, Models: models}).LocalDefault
}

// invokeModel runs one request on agent's own invoker.
func invokeModel(ctx context.Context, n *Node, agent string, p proto.ModelRunParams) (proto.ModelRunAnswer, error) {
	invoker, err := n.modelInvoker(agent)
	if err != nil {
		return proto.ModelRunAnswer{}, err
	}
	return invoker.Invoke(ctx, agentexec.ModelInvokeRequest{Params: p, Timeout: context.DeadlineExceeded})
}

func TestManagedClaudeModelListWithNode(t *testing.T) {
	for _, setup := range []string{
		"NVM", "Homebrew prefix", "Node on service PATH", "Node from shell startup", "Claude shell wrapper",
	} {
		t.Run(setup, func(t *testing.T) {
			testManagedClaudeWithNode(t, setup, false)
		})
	}
}

func TestManagedClaudeLaunchPreservesPath(t *testing.T) {
	testManagedClaudeWithNode(t, "Homebrew prefix", true)
}

func testManagedClaudeWithNode(t *testing.T, setup string, ordinaryLaunch bool) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses Unix npm launchers and node sockets")
	}
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("no zsh")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no Node.js to run the npm launcher fixture")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	home := launchKeyHome(t)
	n, _ := testNode(t)
	n.home, n.dir = home, filepath.Dir(nodeclient.SocketPath())
	programDir := filepath.Join(home, "Persona Link")
	if err := os.MkdirAll(programDir, 0o700); err != nil {
		t.Fatal(err)
	}
	n.bin = filepath.Join(programDir, "personad")
	if err := os.Symlink(self, n.bin); err != nil {
		t.Fatal(err)
	}
	serviceBin := filepath.Join(home, "service-bin")
	link := func(target, path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
	}
	link(zsh, filepath.Join(serviceBin, "zsh"))
	t.Setenv("NVM_DIR", "")
	t.Setenv("PERSONA_NODEJS", "")
	t.Setenv("PATH", serviceBin)
	localClaude := filepath.Join(home, ".local", "bin", "claude")
	cli := localClaude
	var prefix string
	if setup == "NVM" {
		root := filepath.Join(home, "custom NVM")
		prefix = filepath.Join(root, "versions", "node", "v22.1.0")
		t.Setenv("NVM_DIR", root)
		// The service knows one Node installation; a different interpreter on PATH must not win.
		t.Setenv("PERSONA_NODEJS", filepath.Join(prefix, "bin", "node"))
		writeExecutable(t, filepath.Join(serviceBin, "node"), "#!/bin/sh\nexit 17\n")
	} else if setup == "Homebrew prefix" {
		prefix = filepath.Join(home, "opt", "homebrew")
	}
	if prefix != "" {
		cli = filepath.Join(prefix, "lib", "node_modules", "@anthropic-ai", "claude-code", "cli.js")
		bin := filepath.Join(prefix, "bin")
		rel, err := filepath.Rel(bin, cli)
		if err != nil {
			t.Fatal(err)
		}
		link(rel, filepath.Join(bin, "claude"))
		link(node, filepath.Join(bin, "node"))
		if setup == "Homebrew prefix" {
			link(filepath.Join(bin, "claude"), localClaude)
		}
	} else if setup == "Node on service PATH" {
		link(node, filepath.Join(serviceBin, "node"))
	}
	if ordinaryLaunch {
		writeExecutable(t, filepath.Join(serviceBin, "node"),
			"#!/bin/sh\nFIXTURE_NODE=service exec "+shellQuote(node)+` "$@"`+"\n")
		writeExecutable(t, filepath.Join(serviceBin, "fixture-tool"), "#!/bin/sh\nexit 0\n")
		writeExecutable(t, filepath.Join(prefix, "bin", "fixture-tool"), "#!/bin/sh\nexit 17\n")
	}

	shellWrapper := setup == "Claude shell wrapper"
	if shellWrapper {
		cli = filepath.Join(home, "wrapped Claude", "cli.js")
		writeExecutable(t, localClaude, "#!/bin/sh\nexec node "+shellQuote(cli)+` "$@"`+"\n")
	}
	shellSetup := setup == "Node from shell startup" || shellWrapper
	wantPath := serviceBin
	rc := `: > "$HOME/rc-ran"` + "\n/bin/sleep 20\n"
	if shellSetup {
		shellBin := filepath.Join(home, "shell runtime", "bin")
		link(node, filepath.Join(shellBin, "node"))
		// The login shell may also expose a system Claude ahead of ~/.local/bin.
		link(localClaude, filepath.Join(shellBin, "claude"))
		wantPath = shellBin + ":" + loginShellPATH(t, serviceBin)
		rc = `: > "$HOME/rc-ran"` + "\nexport PATH=" + shellQuote(shellBin) + `:"$PATH"` + "\n"
	}
	if secgate.OpGuardActive(n.dir) {
		wantPath = prependPathList(wantPath, secgate.OpGuardBinDir(n.dir))
	}
	t.Setenv("FIXTURE_EXPECTED_PATH", wantPath)
	writeFile(t, filepath.Join(home, ".zshrc"), rc)
	writeExecutable(t, cli, `#!/usr/bin/env node
const fs = require('node:fs');
const readline = require('node:readline');
const args = process.argv.slice(2);
if (process.env.PATH !== process.env.FIXTURE_EXPECTED_PATH || process.env.PERSONA_MANAGED_MODEL_PROBE !== undefined) {
  throw new Error('Managed Claude inherited a changed PATH or the internal probe marker');
}
if (args.includes('--version')) {
  const {spawnSync} = require('node:child_process');
  if (process.env.FIXTURE_NODE !== 'service' || process.env.ANTHROPIC_AUTH_TOKEN !== 'probe-fixture' ||
      spawnSync('fixture-tool').status !== 0) {
    throw new Error('Managed Claude did not use the Node.js and tool from the service PATH');
  }
  process.exit(0);
}
const settings = JSON.parse(fs.readFileSync(args[args.indexOf('--settings') + 1]));
const rl = readline.createInterface({input: process.stdin});
rl.on('line', (line) => {
  const req = JSON.parse(line);
  if (req.type !== 'control_request' || req.request.subtype !== 'initialize' ||
      !settings.disableAllHooks || settings.env.ANTHROPIC_AUTH_TOKEN !== 'probe-fixture' ||
      process.env.ANTHROPIC_AUTH_TOKEN !== 'probe-fixture' ||
      !args.includes('stream-json') || !args.includes('--verbose')) {
    throw new Error('Missing managed model probe configuration');
  }
  console.log(JSON.stringify({type: 'control_response', response: {
    subtype: 'success', request_id: req.request_id, response: {models: [
      {value: 'npm-model', displayName: 'NPM model'}
    ]}
  }}));
});
`)
	t.Setenv("ZDOTDIR", home)
	t.Setenv("SHELL", "/bin/zsh")
	t.Setenv("NODE_OPTIONS", "")
	t.Setenv("NODE_TEST_LAUNCH", "1")
	n.setManaged([]proto.ManagedLauncher{{Name: "store", APIKey: "probe-fixture", Auth: "bearer"}})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := n.listenOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if ordinaryLaunch {
		out, err := exec.CommandContext(ctx, n.bin, "launch", "store", "--version").CombinedOutput()
		if err != nil {
			t.Fatalf("managed launch: %v: %s", err, out)
		}
	} else {
		models, err := modelsOf(ctx, n, "store", "claude")
		if err != nil || len(models) != 1 || models[0].ID != "npm-model" {
			t.Fatalf("managed models = %+v, %v", models, err)
		}
	}
	if _, err := os.Stat(filepath.Join(home, "rc-ran")); (shellSetup && err != nil) || (!shellSetup && !os.IsNotExist(err)) {
		t.Fatalf("shell initialization: expected ran=%t, stat error=%v", shellSetup, err)
	}
}

// fakeCLIHome is a home whose ~/.zshrc defines launchers running a fake claude (on PATH) that writes its arguments
// to args.txt, answers initialize with the model its launcher set and then waits, as a real one waits for a message.
func fakeCLIHome(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("zsh"); err != nil {
		t.Skip("no zsh")
	}
	home := t.TempDir()
	bin := filepath.Join(home, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	claude := `#!/bin/sh
for a in "$@"; do printf '%s\n' "$a"; done > "$HOME/args.txt"
for a in "$@"; do case "$a" in /*settings*) cat "$a" > "$HOME/settings.txt" ;; esac; done
read line
echo "a line that is no JSON"
echo '{"type":"control_response","response":{"subtype":"success","request_id":"persona-models","response":{"models":[{"value":"default","resolvedModel":"'"$LAUNCHER_MODEL"'","displayName":"Default"}]}}}'
sleep 60
`
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(claude), 0o700); err != nil {
		t.Fatal(err)
	}
	zshrc := `mine() { LAUNCHER_MODEL=model-of-mine command claude "$@" }
fixed() { LAUNCHER_MODEL=fixed-model command claude --model fixed-model "$@" }
`
	if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte(zshrc), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // os.UserHomeDir on Windows
	t.Setenv("ZDOTDIR", home)
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	// macOS path_helper can put an installed CLI ahead of the fixtures in a login shell.
	writeFile(t, filepath.Join(home, ".zprofile"), "export PATH=\"$HOME/bin:$PATH\"\n")
	// The probe's login shell inherits this process's environment, and a runner started from an agent has the
	// agent's model and effort there (Claude Code sets ANTHROPIC_MODEL, CLAUDE_CODE_EFFORT_LEVEL, ...): they would
	// decide the fixture's default model and effort (#9113). t.Setenv restores each one afterwards.
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "ANTHROPIC_") || strings.HasPrefix(name, "CLAUDE_") {
			t.Setenv(name, "")
			os.Unsetenv(name)
		}
	}
	shellLaunchersOf(t, proto.Launcher{Name: "mine"}, proto.Launcher{Name: "fixed"})
	tkSetDiscoverySettings(map[string]string{})
	return home
}

// The list comes from the CLI run as the launcher runs it (its environment), with hooks off, and the CLI is not
// waited for once it has answered.
func TestLauncherModelsRunsTheLauncher(t *testing.T) {
	home := fakeCLIHome(t)
	n, _ := testNode(t)
	n.home = home
	started := time.Now()
	res, err := n.launcherModels(context.Background(), "mine", "claude", true)
	if err != nil {
		t.Fatal(err)
	}
	if took := time.Since(started); took > 20*time.Second {
		t.Fatalf("waited %v for the CLI to exit", took)
	}
	if res.Agent != "claude" || res.Locked != "" || len(res.Models) != 1 || res.Models[0].Resolved != "model-of-mine" || !res.Models[0].Default {
		t.Fatalf("got %+v", res)
	}
	args, _ := os.ReadFile(filepath.Join(home, "args.txt"))
	for _, want := range []string{"-p", "--input-format", "stream-json", "--settings"} {
		if !slices.Contains(strings.Split(string(args), "\n"), want) {
			t.Fatalf("claude got %q", args)
		}
	}
	settings, _ := os.ReadFile(filepath.Join(home, "settings.txt"))
	if !strings.Contains(string(settings), `"disableAllHooks":true`) {
		t.Fatalf("settings %q", settings)
	}

	// Kept: the second ask does not run the CLI again.
	os.Remove(filepath.Join(home, "args.txt"))
	if _, err := n.launcherModels(context.Background(), "mine", "claude", false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, "args.txt")); err == nil {
		t.Fatal("asked the CLI again")
	}
}

func TestCodexModelProbePassesAppServerToExecutable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX launcher scripts")
	}
	home := fakeCLIHome(t)
	dir := filepath.Join(home, "CLI tools")
	t.Setenv("SHELL", "/bin/zsh")
	writeFile(t, filepath.Join(home, ".zshrc"), "export PATH=\"$HOME/CLI tools:$PATH\"\n")
	for _, tc := range []struct{ label, name, command string }{
		{"absolute", "codex", filepath.Join(dir, "codex")},
		{"named wrapper", "custom-codex", filepath.Join(dir, "custom-codex")},
		{"shell", "codex", "codex"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			writeExecutable(t, filepath.Join(dir, tc.name), `#!/bin/sh
[ "$#" = 1 ] && [ "$1" = app-server ] || { echo "unexpected arguments: $*" >&2; exit 1; }
read -r line
echo '{"jsonrpc":"2.0","id":1,"result":{}}'
read -r line
read -r line
echo '{"jsonrpc":"2.0","id":2,"result":{"data":[{"id":"example","model":"example"}]}}'
`)
			withCodexLaunchers(t, map[string][]string{tc.name: {tc.command}})
			models, err := modelsOf(t.Context(), &Node{}, tc.name, "codex")
			if err != nil || len(models) != 1 || models[0].ID != "example" {
				t.Fatalf("models = %+v, err = %v", models, err)
			}
		})
	}
}

// A managed Codex provider's list is its codex's app-server's, through personad launch: the node used to run
// `personad launch <name>` alone, whose codex started its TUI ("stdin is not a terminal") and listed nothing.
func TestManagedCodexModelsAskTheAppServer(t *testing.T) {
	home := fakeCLIHome(t)
	n, _ := testNode(t)
	n.home, n.dir = home, filepath.Join(home, ".persona")
	// personad launch, as the provider's codex: an app-server when asked for one, else a TUI with no terminal.
	n.bin = filepath.Join(home, "bin", "personad")
	writeFile(t, n.bin, `#!/bin/sh
printf '%s\n' "$@" > "$HOME/personad-args.txt"
case " $* " in *" app-server "*) ;; *) echo "Error: stdin is not a terminal" >&2; exit 1 ;; esac
read line
echo '{"jsonrpc":"2.0","id":1,"result":{"userAgent":"codex"}}'
read line
read line
echo '{"jsonrpc":"2.0","id":2,"result":{"data":[{"id":"example-big","model":"example-big","displayName":"Example Big","hidden":false,"defaultReasoningEffort":"high","supportedReasoningEfforts":[{"reasoningEffort":"low"},{"reasoningEffort":"high"}]},{"id":"example-plain","model":"example-plain","displayName":"Example Plain","hidden":false,"defaultReasoningEffort":"none","supportedReasoningEfforts":[]}],"nextCursor":null}}'
sleep 60
`)
	if err := os.Chmod(n.bin, 0o755); err != nil {
		t.Fatal(err)
	}
	n.setManaged([]proto.ManagedLauncher{{Name: "gw", Agent: "codex", BaseURL: "http://127.0.0.1:9/v1", APIKey: "k", Model: "example-big"}})
	res, err := n.launcherModels(context.Background(), "gw", "", true)
	if err != nil {
		t.Fatal(err)
	}
	args, _ := os.ReadFile(filepath.Join(home, "personad-args.txt"))
	if got := strings.Fields(string(args)); !slices.Equal(got, []string{"launch", "gw", "app-server"}) {
		t.Fatalf("personad got %q", got)
	}
	if res.Agent != "codex" || len(res.Models) != 2 {
		t.Fatalf("got %+v", res)
	}
	big, plain := res.Models[0], res.Models[1]
	if big.ID != "example-big" || !slices.Equal(big.Efforts, []string{"low", "high"}) || big.DefaultEffort != "high" {
		t.Fatalf("example-big %+v", big)
	}
	if plain.ID != "example-plain" || len(plain.Efforts) != 0 || plain.DefaultEffort != "" {
		t.Fatalf("a model that takes no level: %+v", plain)
	}
}

func TestManagedCodexModelProbeHome(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a Unix npm launcher and node socket")
	}
	home := launchKeyHome(t)
	n, _ := testNode(t)
	n.home, n.dir = home, filepath.Dir(nodeclient.SocketPath())
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	n.bin = self
	localBin := filepath.Join(home, ".local", "bin")
	writeExecutable(t, filepath.Join(localBin, "codex"), `#!/usr/bin/env node
case " $* " in *" app-server "*) ;; *) exit 17 ;; esac
[ -z "$PERSONA_MANAGED_MODEL_PROBE" ] || exit 18
printf '%s' "$CODEX_HOME"
`)
	writeExecutable(t, filepath.Join(localBin, "node"), "#!/bin/sh\nexec /bin/sh \"$@\"\n")
	serviceBin := filepath.Join(home, "service-bin")
	writeExecutable(t, filepath.Join(serviceBin, "node"), "#!/bin/sh\nexit 19\n")
	writeFile(t, filepath.Join(home, ".zshrc"), `: > "$HOME/rc-ran"`+"\n")
	t.Setenv("PATH", serviceBin+":/usr/bin:/bin")
	t.Setenv("PERSONA_NODEJS", "")
	t.Setenv("SHELL", "/bin/zsh")
	t.Setenv("ZDOTDIR", home)
	t.Setenv("NODE_TEST_LAUNCH", "1")
	inheritedHome := filepath.Join(home, "inherited codex")
	providerHome := filepath.Join(home, "provider codex")
	t.Setenv("CODEX_HOME", inheritedHome)
	if _, err := n.listenOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	const gateway = "https://gw.example.com/v1"
	for _, tc := range []struct {
		name, baseURL, providerEnv, wantHome string
		isolate                              bool
	}{
		{name: "custom gateway", baseURL: gateway, isolate: true},
		{name: "default gateway", wantHome: inheritedHome},
		{name: "provider home", baseURL: gateway, providerEnv: "export CODEX_HOME=" + shellQuote(providerHome), wantHome: providerHome},
		{name: "explicit empty home", baseURL: gateway, providerEnv: "CODEX_HOME="},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n.setManaged([]proto.ManagedLauncher{{Name: "gw", Agent: "codex", BaseURL: tc.baseURL, Env: tc.providerEnv}})
			dir := t.TempDir()
			isolatedHome := filepath.Join(dir, "codex-home")
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cmd, err := modelsCommand(ctx, n, "gw", "codex", dir)
			if err != nil {
				t.Fatal(err)
			}
			if cmd.Path != n.bin || cmd.Dir != dir {
				t.Fatalf("probe executable = %q in %q, want %q in %q", cmd.Path, cmd.Dir, n.bin, dir)
			}
			if !slices.Equal(cmd.Args[1:], []string{"launch", "gw", "app-server"}) {
				t.Fatalf("probe command args = %q, want launch gw app-server", cmd.Args[1:])
			}
			wantHome := tc.wantHome
			if tc.isolate {
				wantHome = isolatedHome
				if st, err := os.Stat(isolatedHome); err != nil || !st.IsDir() || st.Mode().Perm() != 0o700 {
					t.Fatalf("private Codex home: %v, %v", st, err)
				}
			} else if _, err := os.Stat(isolatedHome); !os.IsNotExist(err) {
				t.Fatalf("unexpected temporary Codex home: %v", err)
			}
			out, err := cmd.CombinedOutput()
			if err != nil || string(out) != wantHome {
				t.Fatalf("Codex saw CODEX_HOME %q, want %q: %v", out, wantHome, err)
			}
			if _, err := os.Stat(filepath.Join(home, "rc-ran")); !os.IsNotExist(err) {
				t.Fatalf("shell startup ran during the direct probe: %v", err)
			}
		})
	}
}

func TestManagedClaudeModelProbeConfigDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a Unix launcher, shell startup, and node socket")
	}
	shell, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("no zsh")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no Node.js to run the launcher fixture")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, fallback := range []bool{false, true} {
		mode := "direct"
		if fallback {
			mode = "shell fallback"
		}
		t.Run(mode, func(t *testing.T) {
			home := launchKeyHome(t)
			n, _ := testNode(t)
			n.home, n.dir, n.bin = home, filepath.Dir(nodeclient.SocketPath()), self
			localBin := filepath.Join(home, ".local", "bin")
			serviceBin := filepath.Join(home, "service-bin")
			shellBin := filepath.Join(home, "shell-bin")
			for _, dir := range []string{serviceBin, shellBin} {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(shell, filepath.Join(serviceBin, "zsh")); err != nil {
				t.Fatal(err)
			}
			nodeBin := serviceBin
			if fallback {
				nodeBin = shellBin
			}
			if err := os.Symlink(node, filepath.Join(nodeBin, "node")); err != nil {
				t.Fatal(err)
			}
			inherited := filepath.Join(home, ".claude")
			shellProfile := filepath.Join(home, "shell profile")
			launcherProfile := filepath.Join(home, "launcher profile")
			for _, profile := range []string{inherited, shellProfile, launcherProfile} {
				writeFile(t, filepath.Join(profile, "settings.json"), `{"env":{"ANTHROPIC_MODEL":"other-gateway-model"},"modelPicker":{"options":[{"model":"other-gateway-model"}]}}`)
				writeFile(t, filepath.Join(profile, "cache", "gateway-models.json"), `{"models":["cached-gateway-model"]}`)
			}
			// Reproduce startup diagnostics without depending on the host's global zshrc.
			const shellWarning = "compdump:136: command not found: mv"
			writeFile(t, filepath.Join(home, ".zshrc"), "print -u2 -- "+shellQuote(shellWarning)+"\nexport CLAUDE_CONFIG_DIR="+shellQuote(shellProfile)+
				"\nexport PATH="+shellQuote(shellBin+":"+localBin)+`:"$PATH"`+"\n")
			writeExecutable(t, filepath.Join(localBin, "claude"), `#!/usr/bin/env node
const fs = require('node:fs');
const path = require('node:path');
const args = process.argv.slice(2);
const dir = process.env.CLAUDE_CONFIG_DIR;
console.log(JSON.stringify({
  dir,
  settings: fs.existsSync(path.join(dir, 'settings.json')),
  cache: fs.existsSync(path.join(dir, 'cache', 'gateway-models.json')),
  flags: JSON.parse(fs.readFileSync(args[args.indexOf('--settings') + 1]))
}));
`)
			t.Setenv("PATH", serviceBin)
			t.Setenv("NVM_DIR", "")
			t.Setenv("PERSONA_NODEJS", "")
			t.Setenv("NODE_OPTIONS", "")
			t.Setenv("SHELL", shell)
			t.Setenv("ZDOTDIR", home)
			t.Setenv("NODE_TEST_LAUNCH", "1")
			t.Setenv("CLAUDE_CONFIG_DIR", inherited)
			if _, err := n.listenOnce(t.Context()); err != nil {
				t.Fatal(err)
			}

			const gateway = "https://gateway.example.com"
			officialProfile := inherited
			if fallback {
				officialProfile = shellProfile
			}
			for _, tc := range []struct {
				name, base, env, profile string
				isolate                  bool
			}{
				{name: "custom gateway", base: gateway, isolate: true},
				{name: "endpoint from launcher env", env: "ANTHROPIC_BASE_URL=" + gateway, isolate: true},
				{name: "standard endpoint", base: "https://" + proto.AnthropicAPIHost, profile: officialProfile},
				{name: "explicit profile", base: gateway, env: "CLAUDE_CONFIG_DIR=" + shellQuote(launcherProfile), profile: launcherProfile},
			} {
				t.Run(tc.name, func(t *testing.T) {
					n.setManaged([]proto.ManagedLauncher{{Name: "gateway", BaseURL: tc.base, Env: tc.env}})
					dir := filepath.Join(t.TempDir(), "probe with spaces")
					if err := os.Mkdir(dir, 0o700); err != nil {
						t.Fatal(err)
					}
					ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
					defer cancel()
					cmd, err := modelsCommand(ctx, n, "gateway", "claude", dir)
					if err != nil {
						t.Fatal(err)
					}
					if direct := cmd.Path == n.bin; direct == fallback {
						t.Fatalf("probe executable = %q, direct probe expected = %t", cmd.Path, !fallback)
					}
					profile := tc.profile
					isolated := filepath.Join(dir, "claude-config")
					if tc.isolate {
						profile = isolated
						if info, err := os.Stat(isolated); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
							t.Fatalf("temporary Claude config directory: %v, %v", info, err)
						}
					} else if _, err := os.Stat(isolated); !os.IsNotExist(err) {
						t.Fatalf("unexpected temporary Claude config directory: %v", err)
					}
					var stderr strings.Builder
					cmd.Stderr = &stderr
					out, err := cmd.Output()
					if err != nil {
						t.Fatalf("probe: %v; stdout: %q; stderr: %q", err, out, stderr.String())
					}
					var got struct {
						Dir             string
						Settings, Cache bool
						Flags           map[string]any
					}
					if err := json.Unmarshal(out, &got); err != nil {
						t.Fatalf("probe output %q: %v; stderr: %q", out, err, stderr.String())
					}
					if fallback && !strings.Contains(stderr.String(), shellWarning) {
						t.Fatalf("probe stderr = %q, want shell startup diagnostic %q", stderr.String(), shellWarning)
					}
					if got.Dir != profile || got.Settings == tc.isolate || got.Cache == tc.isolate {
						t.Fatalf("probe profile = %q (settings: %t, cache: %t), want %q (files: %t)",
							got.Dir, got.Settings, got.Cache, profile, !tc.isolate)
					}
					if got.Flags["disableAllHooks"] != true {
						t.Fatal("probe would run hooks")
					}
					if tc.isolate {
						env, _ := got.Flags["env"].(map[string]any)
						if _, set := env["ANTHROPIC_MODEL"]; set || got.Flags["modelPicker"] != nil {
							t.Fatal("probe flags include overrides from the inherited profile")
						}
					}
				})
			}
		})
	}
}

// A list past its TTL is answered at once, and the CLI is asked again in the background for the next ask (#1501): the
// picker does not wait seconds for the login shell and the CLI every ten minutes.
func TestLauncherModelsAnswersAnExpiredListAtOnce(t *testing.T) {
	home := fakeCLIHome(t)
	n, _ := testNode(t)
	n.home = home
	if res, err := n.launcherModels(context.Background(), "mine", "claude", true); err != nil || len(res.Models) != 1 || res.Models[0].Resolved != "model-of-mine" {
		t.Fatalf("first ask: %+v %v", res, err)
	}
	// The launcher now answers slowly with another model, and the kept list has expired.
	zshrc := "mine() { sleep 2; LAUNCHER_MODEL=model-of-mine-2 command claude \"$@\" }\n"
	if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte(zshrc), 0o600); err != nil {
		t.Fatal(err)
	}
	launcherModelsCache.Lock()
	for k := range launcherModelsCache.at {
		if strings.HasPrefix(k, home+"\x00") {
			launcherModelsCache.at[k] = time.Now().Add(-launcherModelsTTL - time.Minute)
		}
	}
	launcherModelsCache.Unlock()

	started := time.Now()
	res, err := n.launcherModels(context.Background(), "mine", "claude", false)
	if err != nil {
		t.Fatal(err)
	}
	if took := time.Since(started); took > time.Second {
		t.Fatalf("an expired list waited %v for the CLI", took)
	}
	if len(res.Models) != 1 || res.Models[0].Resolved != "model-of-mine" {
		t.Fatalf("expired ask: %+v", res)
	}
	// The background ask replaces it; asks meanwhile join it and keep answering the kept list.
	deadline := time.Now().Add(30 * time.Second)
	for {
		res, err = n.launcherModels(context.Background(), "mine", "claude", false)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Models) == 1 && res.Models[0].Resolved == "model-of-mine-2" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the background ask never replaced the list: %+v", res)
		}
		time.Sleep(50 * time.Millisecond) // sleep-ok: the poll interval of a wait bounded by the deadline above
	}

	// Too old to show: the ask waits for the CLI, as it does with no list.
	launcherModelsCache.Lock()
	for k := range launcherModelsCache.at {
		if strings.HasPrefix(k, home+"\x00") {
			launcherModelsCache.at[k] = time.Now().Add(-launcherModelsStale - time.Minute)
		}
	}
	launcherModelsCache.Unlock()
	zshrc = "mine() { LAUNCHER_MODEL=model-of-mine-3 command claude \"$@\" }\n"
	if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte(zshrc), 0o600); err != nil {
		t.Fatal(err)
	}
	if res, err := n.launcherModels(context.Background(), "mine", "claude", false); err != nil || len(res.Models) != 1 || res.Models[0].Resolved != "model-of-mine-3" {
		t.Fatalf("a list past launcherModelsStale was answered: %+v %v", res, err)
	}
}

// A launcher that passes its own --model would start with it whatever is picked: the list says so.
func TestLauncherModelsLockedByFixedModel(t *testing.T) {
	home := fakeCLIHome(t)
	n, _ := testNode(t)
	n.home = home
	res, err := n.launcherModels(context.Background(), "fixed", "claude", true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Locked == "" || len(res.Models) != 1 {
		t.Fatalf("got %+v", res)
	}
}

// Asking a launcher for its models runs it, so a name this machine does not offer as a launcher is not run, unless the
// hub says its hub.json names it.
func TestLauncherModelsOnlyRunsKnownLaunchers(t *testing.T) {
	home := fakeCLIHome(t)
	n, _ := testNode(t)
	// A node directory of its own: the managed launcher's merged settings would otherwise land in the source tree.
	n.home, n.dir = home, filepath.Join(home, ".persona")
	marker := filepath.Join(home, "ran")
	f, err := os.OpenFile(filepath.Join(home, ".zshrc"), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("notalauncher() { echo ran >> " + marker + " }\n"); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	ask := func(name string, configured bool) error {
		params, _ := json.Marshal(map[string]any{"name": name, "refresh": true, "configured": configured})
		_, err := n.handle(context.Background(), "launchers.models", params)
		return err
	}
	for _, name := range []string{"notalauncher", "true"} {
		if err := ask(name, false); err == nil {
			t.Errorf("asked %s, not a launcher, for its models", name)
		}
	}
	if b, err := os.ReadFile(marker); err == nil {
		t.Fatalf("ran what is not a launcher: %s", b)
	}
	if err := ask("mine", false); err != nil {
		t.Fatalf("a launcher of this machine: %v", err)
	}
	_ = ask("notalauncher", true) // the hub vouches for it: asked, whatever it answers
	if _, err := os.ReadFile(marker); err != nil {
		t.Fatalf("a launcher in hub.json was not asked: %v", err)
	}
	_ = os.Remove(marker)
	params, _ := json.Marshal(map[string]any{"name": "notalauncher", "agent_type": "claude", "refresh": true}) // an old hub says it with this
	_, _ = n.handle(context.Background(), "launchers.models", params)
	if _, err := os.ReadFile(marker); err != nil {
		t.Fatalf("a launcher with its type from hub.json was not asked: %v", err)
	}
	n.setManaged([]proto.ManagedLauncher{{Name: "managed"}})
	for _, name := range []string{"claude", "traex", "managed"} {
		if err := ask(name, false); err != nil && strings.Contains(err.Error(), "unknown launcher") {
			t.Errorf("%s refused: %v", name, err)
		}
	}
}

// A runtime's launcher is a launcher too, though no shell lists it.
func TestLauncherModelsKnowsRuntimeLaunchers(t *testing.T) {
	saveAndRestoreNodeLauncherState(t)
	n, _ := runtimeNode(t)
	dialRuntime(t, n, dshHello())
	var name string
	for _, l := range n.runtimes.launchers() {
		name = l.Name
	}
	if name == "" {
		t.Fatal("no runtime launcher")
	}
	params, _ := json.Marshal(map[string]any{"name": name})
	if _, err := n.handle(context.Background(), "launchers.models", params); err != nil && strings.Contains(err.Error(), "unknown launcher") {
		t.Fatalf("%s refused: %v", name, err)
	}
}

func TestLauncherModelsTraex(t *testing.T) {
	saveAndRestoreNodeLauncherState(t)
	n, _ := testNode(t)
	t.Setenv("HOME", n.home)
	t.Setenv("ZDOTDIR", n.home)
	for _, rc := range []string{".bashrc", ".zshrc"} {
		writeFile(t, filepath.Join(n.home, rc), "printf 'Shell startup [notice]\\n'\n")
	}
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	script := `#!/bin/sh
case "$#:$*" in
  '2:debug models')
    test "$TRAE_TEST_LEGACY" != 1 || exit 2
    printf '%s\n' '{"models":[{"config_name":"example-fast","slug":"Example Fast","description":"Fast model","default_reasoning_level":"medium","supported_reasoning_levels":[{"effort":"medium"},{"effort":"xhigh"}],"visibility":"list"},{"config_name":"hidden","visibility":"hide"},{"config_name":"example-fast","slug":"Duplicate"},{"slug":"Display only"},{"config_name":"--flag"},{"config_name":"example-small"}]}'
    ;;
  '2:models --json')
    printf '%s\n' '[{"config_name":"example-fast","name":"Example Fast","description":"Fast model","backend_model":"backend-only"},{"config_name":"example-small"}]'
    ;;
  *) exit 2 ;;
esac
`
	fakeexe.WriteMode(t, filepath.Join(bin, "traex"), script, 0o700) // traex.exe on Windows (#32726)
	res, err := n.launcherModels(context.Background(), traexAgent, "", true)
	want := []proto.AgentModel{
		{ID: "example-fast", Name: "Example Fast", Description: "Fast model", Efforts: []string{"medium", "xhigh"}, DefaultEffort: "medium"},
		{ID: "example-small", Name: "example-small"},
	}
	if err != nil || res.Agent != traexAgent || len(res.Models) != len(want) {
		t.Fatalf("got %+v %v", res, err)
	}
	for i, m := range res.Models {
		if m.ID != want[i].ID || m.Name != want[i].Name || m.Description != want[i].Description || m.Default ||
			!slices.Equal(m.Efforts, want[i].Efforts) || m.DefaultEffort != want[i].DefaultEffort {
			t.Errorf("model %d = %+v, want %+v", i, m, want[i])
		}
	}
	t.Setenv("TRAE_TEST_LEGACY", "1")
	cached, err := n.launcherModels(context.Background(), traexAgent, "", false)
	if err != nil || len(cached.Models) != 2 || !slices.Equal(cached.Models[0].Efforts, []string{"medium", "xhigh"}) {
		t.Fatalf("cached TRAE catalog: %+v, %v", cached, err)
	}
	fallback, err := n.launcherModels(context.Background(), traexAgent, "", true)
	if err != nil || len(fallback.Models) != 2 || fallback.Models[0].ID != "example-fast" || len(fallback.Models[0].Efforts) != 0 {
		t.Fatalf("public TRAE catalog: %+v, %v", fallback, err)
	}
}

func TestLauncherModelsCursor(t *testing.T) {
	saveAndRestoreNodeLauncherState(t)
	n, _ := testNode(t)
	t.Setenv("HOME", n.home)
	t.Setenv("ZDOTDIR", n.home)
	for _, rc := range []string{".bashrc", ".zshrc"} {
		// Include banner lines with " - " and an unterminated OSC sequence to ensure framing isolates the catalog.
		writeFile(t, filepath.Join(n.home, rc), "printf 'Shell banner - ignored\\n\\033]1337;CurrentDir=/tmp\\007'\n")
	}
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	// Ensure the editor's `cursor` binary on PATH is never invoked instead of `cursor-agent`.
	fakeexe.WriteMode(t, filepath.Join(bin, "cursor"), "#!/bin/sh\nexit 17\n", 0o700) // cursor.exe on Windows (#32726)
	script := `#!/bin/sh
if [ "$#" != 1 ] || [ "$1" != "models" ]; then
  exit 2
fi
if [ "$CURSOR_TEST_FAIL" = "1" ]; then
  echo "[ERROR]: gitstatus failed to initialize." >&2
  echo "Authentication failed: run cursor-agent login." >&2
  exit 1
fi
printf 'Available models\n\nauto - Auto (default)\ncomposer-2.5 - Composer 2.5\ngpt-6.2-sol-low - GPT-6.2 Sol Low\ngpt-6.2-sol-high - GPT-6.2 Sol High\n'
`
	fakeexe.WriteMode(t, filepath.Join(bin, "cursor-agent"), script, 0o700)
	res, err := n.launcherModels(context.Background(), cursorAgent, "", true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Agent != cursorAgent || res.EffortRule != proto.EffortRuleListed || res.Locked != "" || len(res.Models) != 3 {
		t.Fatalf("got %+v", res)
	}
	if res.Models[0].ID != "auto" || res.Models[0].Name != "Auto" || !res.Models[0].Default || len(res.Models[0].EffortOptions) != 0 ||
		res.Models[1].ID != "composer-2.5" || len(res.Models[1].EffortOptions) != 0 ||
		res.Models[2].ID != "gpt-6.2-sol" || res.Models[2].Name != "GPT-6.2 Sol" ||
		!slices.Equal(res.Models[2].EffortOptions, []proto.ModelEffortOption{
			{ID: "low", Model: "gpt-6.2-sol-low"},
			{ID: "high", Model: "gpt-6.2-sol-high"},
		}) {
		t.Fatalf("unexpected models: %+v", res.Models)
	}
	if got, err := n.cursorPaneStartModel(context.Background(), cursorAgent, "gpt-6.2-sol", "low"); err != nil || got != "gpt-6.2-sol-low" {
		t.Fatalf("cursorPaneStartModel(low) = %q, %v", got, err)
	}
	if got, err := n.cursorPaneStartModel(context.Background(), cursorAgent, "gpt-6.2-sol", ""); err != nil || got != "gpt-6.2-sol-high" {
		t.Fatalf("cursorPaneStartModel(default) = %q, %v", got, err)
	}

	// Cached read succeeds without re-running a failing CLI; explicit refresh surfaces the summarized CLI error.
	t.Setenv("CURSOR_TEST_FAIL", "1")
	cached, err := n.launcherModels(context.Background(), cursorAgent, "", false)
	if err != nil || len(cached.Models) != 3 {
		t.Fatalf("cached Cursor catalog: %+v, %v", cached, err)
	}
	if _, err := n.launcherModels(context.Background(), cursorAgent, "", true); err == nil ||
		!strings.Contains(err.Error(), "Authentication failed") || strings.Contains(err.Error(), "gitstatus") {
		t.Fatalf("expected shell-noise-filtered sign-in error on refresh, got %v", err)
	}
}

func TestLauncherModelsRejectsInvalidName(t *testing.T) {
	n, _ := testNode(t)
	if _, err := n.launcherModels(context.Background(), "bad name;", "", false); err == nil {
		t.Fatal("ran an invalid launcher name")
	}
}

// The probe, the gateway (quota) and the --model check run the launcher too: the same rule as its models. A word this
// machine does not offer as a launcher is not run, unless the hub's hub.json names it (#1185).
func TestLauncherProbesOnlyRunKnownLaunchers(t *testing.T) {
	home := fakeCLIHome(t)
	n, _ := testNode(t)
	n.home, n.dir = home, filepath.Join(home, ".persona")
	marker := filepath.Join(home, "ran")
	f, err := os.OpenFile(filepath.Join(home, ".zshrc"), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("notalauncher() { echo ran >> " + marker + " }\n"); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	mprobe.DefaultLauncherCache.ForTestSet("notalauncher", time.Time{}, nil)
	ask := func(method, name string, configured bool) error {
		params, _ := json.Marshal(map[string]any{"name": name, "model": "claude-opus-5-5", "configured": configured})
		_, err := n.handle(context.Background(), method, params)
		return err
	}
	methods := []string{"launchers.probe", "launchers.http", "launchers.model.check"}
	for _, method := range methods {
		for _, name := range []string{"notalauncher", "true"} {
			if err := ask(method, name, false); err == nil || !strings.Contains(err.Error(), "unknown launcher") {
				t.Errorf("%s %s, not a launcher: %v", method, name, err)
			}
		}
	}
	if b, err := os.ReadFile(marker); err == nil {
		t.Fatalf("ran what is not a launcher: %s", b)
	}
	for _, method := range methods {
		if err := ask(method, "mine", false); err != nil && strings.Contains(err.Error(), "unknown launcher") {
			t.Errorf("%s of a launcher of this machine refused: %v", method, err)
		}
	}
	_ = ask("launchers.probe", "notalauncher", true) // the hub vouches for it: asked, whatever it answers
	if _, err := os.ReadFile(marker); err != nil {
		t.Fatalf("a launcher in hub.json was not probed: %v", err)
	}
}

// loginShellPATH is the PATH a zsh started as the node starts it (shellFlag) has before ~/.zshrc, from path: on macOS
// a login shell, whose /etc/zprofile puts path_helper's directories first (#16217); elsewhere path as it is.
func loginShellPATH(t *testing.T, path string) string {
	t.Helper()
	const helper = "/usr/libexec/path_helper"
	if !strings.Contains(shellFlag("zsh"), "l") {
		return path
	}
	if _, err := os.Stat(helper); err != nil {
		return path
	}
	cmd := exec.Command(helper, "-s")
	cmd.Env = []string{"PATH=" + path}
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	// PATH="<dirs>"; export PATH;
	v, ok := strings.CutPrefix(strings.TrimSpace(string(out)), `PATH="`)
	v, _, found := strings.Cut(v, `";`)
	if !ok || !found {
		t.Fatalf("path_helper printed %q", out)
	}
	return v
}

// One alias, first of one Codex account and then of another: neither is ever shown the other's kept list, and a forced
// refresh asks the CLI again.
func TestLauncherModelsKeepAccountsApart(t *testing.T) {
	skipPOSIXOnWindows(t, "Codex shell launcher model discovery")
	home := fakeCLIHome(t)
	n, _ := testNode(t)
	n.home = home
	writeExecutable(t, filepath.Join(home, "bin", "codex"), "#!/bin/sh\nread -r line\necho '{\"id\":1,\"result\":{}}'\nread -r line\nread -r line\n"+
		"printf '{\"id\":2,\"result\":{\"data\":[{\"model\":\"%s\"}]}}\\n' \"$(cat \"$CODEX_HOME/account\")\"\n")
	ask := func(refresh bool, want string) {
		t.Helper()
		got, err := n.launcherModels(t.Context(), "mine", "codex", refresh)
		if err != nil || len(got.Models) != 1 || got.Models[0].ID != want {
			t.Fatalf("refresh=%t: %+v, %v, want %s", refresh, got.Models, err, want)
		}
	}
	use := func(account string) {
		writeFile(t, filepath.Join(home, ".zshrc"), `mine() { CODEX_HOME="$HOME/`+account+`" command codex "$@"; }`+"\n")
	}
	for _, account := range []string{"first", "second"} {
		use(account)
		writeFile(t, filepath.Join(home, account, "account"), account+"-old")
		ask(false, account+"-old")
		writeFile(t, filepath.Join(home, account, "account"), account+"-new")
		ask(false, account+"-old") // kept
		ask(true, account+"-new")  // asked again
		ask(false, account+"-new")
	}
	use("first")
	ask(false, "first-new")
}
