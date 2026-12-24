package node

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestOpGuardShimBlocksInteractiveAndAllowsSafe verifies the PATH shim blocks interactive op commands but delegates --version and whoami.
func TestOpGuardShimBlocksInteractiveAndAllowsSafe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh shim")
	}
	nodeDir := t.TempDir()
	if err := ensureOpGuard(nodeDir); err != nil {
		t.Fatal(err)
	}
	realBin := t.TempDir()
	logFile := filepath.Join(t.TempDir(), "real-op.log")
	fakeProgram(t, filepath.Join(realBin, "op"), `
printf 'ARGS=%s|BIO=%s|CFG=%s\n' "$*" "${OP_BIOMETRIC_UNLOCK_ENABLED-unset}" "${OP_CONFIG_DIR-unset}" >>`+shellQuote(logFile)+`
if [ "${1-}" = "--version" ] || [ "${1-}" = "-v" ] || [ "${1-}" = "version" ]; then
  printf '2.39.0\n'
  exit 0
fi
if [ "${1-}" = "whoami" ]; then
  if [ "${OP_BIOMETRIC_UNLOCK_ENABLED-}" = "false" ]; then
    printf '[ERROR] account is not signed in\n' >&2
    exit 1
  fi
  printf '{"url":"example.1password.com"}\n'
  exit 0
fi
printf 'PROMPTED!\n'
exit 99
`)

	env := withOpGuardEnv([]string{"HOME=" + t.TempDir(), "PATH=" + realBin + ":/usr/bin:/bin"}, nodeDir)

	// Interactive commands must be refused by the shim before ever touching the real op binary.
	for _, args := range [][]string{
		{"vault", "list"},
		{"item", "list"},
		{"item", "get", "GitHub"},
		{"read", "op://Dev/GitHub/token"},
		{"run", "--", "env"},
		{},
		{"--config", "/tmp/x", "vault", "list"},
	} {
		cmd := exec.Command(opGuardShimPath(nodeDir), args...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("op %v succeeded, want refused: %s", args, out)
		}
		text := string(out)
		for _, want := range []string{"Refused:", "onepassword_vaults", "onepassword_search", "onepassword_item", "secret_env", "secret_store"} {
			if !strings.Contains(text, want) {
				t.Errorf("op %v refusal missing %q:\n%s", args, want, text)
			}
		}
		if strings.Contains(text, "onepassword_items") {
			t.Errorf("op %v refusal still contains typo onepassword_items:\n%s", args, text)
		}
	}
	if b, err := os.ReadFile(logFile); err == nil && len(b) > 0 {
		t.Fatalf("real op was invoked by blocked commands:\n%s", b)
	}

	// Non-prompting commands (--version, -v, version, whoami) delegate to real op with guard env still active.
	for _, arg := range []string{"--version", "-v", "version"} {
		cmd := exec.Command(opGuardShimPath(nodeDir), arg)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil || strings.TrimSpace(string(out)) != "2.39.0" {
			t.Fatalf("op %s: err=%v out=%q", arg, err, out)
		}
	}
	whoamiCmd := exec.Command(opGuardShimPath(nodeDir), "whoami")
	whoamiCmd.Env = env
	whoamiOut, whoamiErr := whoamiCmd.CombinedOutput()
	if whoamiErr == nil || !strings.Contains(string(whoamiOut), "not signed in") {
		t.Fatalf("op whoami under disabled desktop integration: err=%v out=%q", whoamiErr, whoamiOut)
	}
	logged, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read real op log: %v", err)
	}
	wantCfg := opGuardConfigDir(nodeDir)
	for _, line := range strings.Split(strings.TrimSpace(string(logged)), "\n") {
		if !strings.Contains(line, "BIO=false") || !strings.Contains(line, "CFG="+wantCfg) {
			t.Errorf("delegated real op missed guard env: %s", line)
		}
	}
}

// TestOpGuardCoversPythonWhichAbsolutePathAndPathReorder proves the two-layer defense catches:
//  1. Indirect invocation via Python `shutil.which("op")` (hits the shim and is refused);
//  2. Direct absolute path `/path/to/real/op` (inherits OP_BIOMETRIC_UNLOCK_ENABLED=false + isolated OP_CONFIG_DIR);
//  3. Interactive shell rc files reordering PATH (environment layer stays inherited, and codexNativeStartScript
//     restores both env vars and PATH ordering).
func TestOpGuardCoversPythonWhichAbsolutePathAndPathReorder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell and python3 test")
	}
	nodeDir := t.TempDir()
	realBin := t.TempDir()
	realOp := filepath.Join(realBin, "op")
	fakeProgram(t, realOp, `
printf 'REAL_OP|BIO=%s|CFG=%s\n' "${OP_BIOMETRIC_UNLOCK_ENABLED-unset}" "${OP_CONFIG_DIR-unset}"
exit 0
`)
	env := withOpGuardEnv([]string{"HOME=" + t.TempDir(), "PATH=" + realBin + ":/usr/bin:/bin"}, nodeDir)

	// 1. Direct absolute path call bypasses PATH shim, but inherits the process environment guard.
	absCmd := exec.Command(realOp, "vault", "list")
	absCmd.Env = env
	absOut, err := absCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("absolute op run failed: %v (%s)", err, absOut)
	}
	wantAbs := "REAL_OP|BIO=false|CFG=" + opGuardConfigDir(nodeDir)
	if strings.TrimSpace(string(absOut)) != wantAbs {
		t.Fatalf("absolute op env = %q, want %q", strings.TrimSpace(string(absOut)), wantAbs)
	}

	// 2. Python script using shutil.which('op') resolves the shim and is refused.
	if py, err := exec.LookPath("python3"); err == nil {
		pyCmd := exec.Command(py, "-c", `
import shutil, subprocess, sys
p = shutil.which("op")
print("WHICH=" + str(p))
r = subprocess.run([p, "item", "list"], capture_output=True, text=True)
print("RC=" + str(r.returncode))
print(r.stderr)
`)
		pyCmd.Env = env
		pyOut, err := pyCmd.CombinedOutput()
		if err != nil {
			t.Fatalf("python test script failed: %v\n%s", err, pyOut)
		}
		text := string(pyOut)
		if !strings.Contains(text, "WHICH="+opGuardShimPath(nodeDir)) || !strings.Contains(text, "RC=1") || !strings.Contains(text, "onepassword_search") {
			t.Fatalf("python shutil.which('op') did not hit shim:\n%s", text)
		}
	}

	// 3. codexNativeStartScript restores guard env and shim PATH even after rc file overwrites both.
	if bash, err := exec.LookPath("bash"); err == nil {
		home := t.TempDir()
		writeFile(t, filepath.Join(home, ".bashrc"),
			"export PATH="+shellQuote(realBin+":/usr/bin:/bin")+"\nexport OP_BIOMETRIC_UNLOCK_ENABLED=true\nexport OP_CONFIG_DIR=/tmp/user-op\n")
		cwd := t.TempDir()
		explicit := append(opGuardEnvList(nodeDir), opGuardBinCarrierEnv+"="+opGuardBinDir(nodeDir))
		carriers, extraEnv := codexShellEnvCarriers(explicit)
		probeBin := filepath.Join(t.TempDir(), "probe-codex")
		fakeProgram(t, probeBin, `printf 'WHICH=%s|BIO=%s|CFG=%s\n' "$(command -v op)" "${OP_BIOMETRIC_UNLOCK_ENABLED-unset}" "${OP_CONFIG_DIR-unset}"`)
		args := append([]string{"-ic", codexNativeStartScript, "persona-codex-start", cwd}, carriers...)
		args = append(args, probeBin)
		cmd := exec.Command(bash, args...)
		cmd.Env = append(withOpGuardEnv([]string{"HOME=" + home, "PATH=" + realBin + ":/usr/bin:/bin"}, nodeDir), extraEnv...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("codexNativeStartScript failed: %v\n%s", err, out)
		}
		text := string(out)
		if !strings.Contains(text, "WHICH="+opGuardShimPath(nodeDir)) ||
			!strings.Contains(text, "BIO=false") ||
			!strings.Contains(text, "CFG="+opGuardConfigDir(nodeDir)) {
			t.Fatalf("codexNativeStartScript did not restore op guard after rc:\n%s", text)
		}
	}
}

// TestOpGuardDoesNotPolluteNodeOrExtensionProcesses asserts the isolation boundary:
// preparing/running the Agent guard never modifies the node's own process environment, and `pluginHost` (which starts
// the `onepassword` extension's resident node process with CleanEnv: true) receives neither guard env vars nor the shim.
func TestOpGuardDoesNotPolluteNodeOrExtensionProcesses(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX pluginHost isolation test")
	}
	t.Setenv(opBiometricUnlockEnv, "")
	_ = os.Unsetenv(opBiometricUnlockEnv)
	t.Setenv(opConfigDirEnv, "")
	_ = os.Unsetenv(opConfigDirEnv)

	nodeDir := t.TempDir()
	if err := ensureOpGuard(nodeDir); err != nil {
		t.Fatal(err)
	}
	_ = opGuardEnvList(nodeDir)
	_ = opGuardCommandPrefix(nodeDir, shellQuote, false)

	// Node process itself stays completely clean.
	if v, ok := os.LookupEnv(opBiometricUnlockEnv); ok {
		t.Fatalf("node process polluted with %s=%q", opBiometricUnlockEnv, v)
	}
	if v, ok := os.LookupEnv(opConfigDirEnv); ok {
		t.Fatalf("node process polluted with %s=%q", opConfigDirEnv, v)
	}
	if strings.Contains(os.Getenv("PATH"), opGuardBinDir(nodeDir)) {
		t.Fatalf("node PATH polluted with op guard bin: %s", os.Getenv("PATH"))
	}

	// Extension node process launched by pluginHost (CleanEnv: true) must NOT inherit guard env or shim PATH.
	realBin := t.TempDir()
	fakeProgram(t, filepath.Join(realBin, "op"), `printf 'REAL_OP\n'`)
	t.Setenv("PATH", realBin+":"+os.Getenv("PATH"))

	pluginsDir := filepath.Join(nodeDir, nodePluginsDir)
	ph := &pluginHost{dir: pluginsDir, running: map[string]*pluginRun{}, uploads: map[string]*pluginUpload{}, logf: func(string, ...any) {}, now: time.Now}
	extDir := ph.versionDir("onepassword", "0.4.6")
	if err := os.MkdirAll(extDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(pluginsDir, "onepassword", pluginOwnMark), "ok")
	writeFile(t, filepath.Join(extDir, ".persona-digest"), "ok")
	envDump := filepath.Join(t.TempDir(), "ext-env.txt")
	prog := filepath.Join(extDir, "ext-probe")
	fakeProgram(t, prog, `
{
  printf 'BIO=%s\n' "${OP_BIOMETRIC_UNLOCK_ENABLED-unset}"
  printf 'CFG=%s\n' "${OP_CONFIG_DIR-unset}"
  printf 'WHICH_OP=%s\n' "$(command -v op 2>/dev/null || echo missing)"
  printf 'PATH=%s\n' "${PATH-}"
} >`+shellQuote(envDump)+`
sleep 30
`)
	initRaw, _ := json.Marshal(extension.InitializeParams{})
	spec := proto.PluginNodeStart{
		ID: "onepassword", Version: "0.4.6", Revision: 1, Keep: extension.KeepAlways,
		Command: "ext-probe", Init: proto.PluginNodeInitPayload(initRaw),
	}
	run, err := ph.run(spec, nodekit.PluginSpecSum(spec))
	if err != nil {
		t.Fatalf("pluginHost.run: %v", err)
	}
	t.Cleanup(func() { ph.stop("onepassword") })
	_ = run

	var dumped string
	waitFor(t, "extension probe environment", func() bool {
		b, err := os.ReadFile(envDump)
		if err != nil || !strings.Contains(string(b), "PATH=") {
			return false
		}
		dumped = string(b)
		return true
	})
	if !strings.Contains(dumped, "BIO=unset") {
		t.Errorf("extension process inherited OP_BIOMETRIC_UNLOCK_ENABLED:\n%s", dumped)
	}
	if !strings.Contains(dumped, "CFG=unset") {
		t.Errorf("extension process inherited OP_CONFIG_DIR:\n%s", dumped)
	}
	if !strings.Contains(dumped, "WHICH_OP="+filepath.Join(realBin, "op")) {
		t.Errorf("extension process did not resolve real op:\n%s", dumped)
	}
	if strings.Contains(dumped, opGuardBinDir(nodeDir)) {
		t.Errorf("extension process PATH contains op-guard shim:\n%s", dumped)
	}
	_ = host.StateRunning
	_ = context.Background()
}

// TestOpBashVerdictUsesCorrectToolNames ensures the Claude PreToolUse gate points to onepassword_search (not the
// nonexistent onepassword_items).
func TestOpBashVerdictUsesCorrectToolNames(t *testing.T) {
	oldOS := opGateOS
	opGateOS = "darwin"
	t.Cleanup(func() { opGateOS = oldOS })
	t.Setenv(opServiceAccountEnv, "")

	why := opBashVerdict("op vault list")
	for _, want := range []string{"onepassword_vaults", "onepassword_search", "onepassword_item", "secret_env", "secret_store"} {
		if !strings.Contains(why, want) {
			t.Errorf("opBashVerdict missing %q: %s", want, why)
		}
	}
	if strings.Contains(why, "onepassword_items") {
		t.Errorf("opBashVerdict still mentions nonexistent onepassword_items: %s", why)
	}
}

// TestCliCallAllowsVerifiedAgentOnePasswordMetadataAndRejectsUnverified verifies that Persona-started Agent sessions
// can call `personad tool onepassword_vaults` / `onepassword_search` / `onepassword_item` (routed via mcp.call as a
// verified non-assistant session, never returning the "assistant only" error), while unverified external callers are
// rejected.
func TestCliCallAllowsVerifiedAgentOnePasswordMetadataAndRejectsUnverified(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no local peer process lookup")
	}
	n, hub := runtimeNode(t)
	var seen []map[string]any
	hub.mu.Lock()
	hub.answer = func(method string, raw json.RawMessage) (any, error, bool) {
		if method != "mcp.call" {
			return nil, nil, false
		}
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		seen = append(seen, p)
		return proto.TextResult("1 vaults Persona can read:\n- Dev (ID vlt1)\n", false), nil, true
	}
	hub.mu.Unlock()

	// Bind a real local Unix socket connection from this process (simulating a Codex thread or Claude session caller).
	dir, err := os.MkdirTemp("", "opcli")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ln, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	clientConn, err := net.Dial("unix", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer clientConn.Close()
	serverConn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer serverConn.Close()

	// 1. Unverified caller (not an assistant and no matching local Agent session): rejected cleanly.
	for _, tool := range onePasswordReadTools {
		res := n.cliCall(context.Background(), serverConn, sockRequest{Name: tool, Args: json.RawMessage(`{}`)})
		if !res.IsError {
			t.Fatalf("%s unverified caller succeeded: %+v", tool, res)
		}
		if strings.Contains(res.Content[0].Text, "只能在助手的对话里用") {
			t.Fatalf("%s returned assistant-only error instead of verified session error: %s", tool, res.Content[0].Text)
		}
	}

	// 2. Verified Claude Agent session (sessions/<pid>.json matches current process): allowed and forwarded to hub.
	claudeDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	const agentSession = "44444444-4444-4444-8444-444444444444"
	writeFile(t, filepath.Join(claudeDir, "sessions", strconv.Itoa(os.Getpid())+".json"), `{"sessionId":"`+agentSession+`"}`)

	for _, tool := range onePasswordReadTools {
		res := n.cliCall(context.Background(), serverConn, sockRequest{Name: tool, Args: json.RawMessage(`{}`)})
		if res.IsError {
			t.Fatalf("%s verified agent call failed: %+v", tool, res)
		}
	}
	if len(seen) != len(onePasswordReadTools) {
		t.Fatalf("hub received %d calls, want %d", len(seen), len(onePasswordReadTools))
	}
	for i, p := range seen {
		if p["name"] != onePasswordReadTools[i] || p["session_id"] != agentSession || p["assistant"] != false {
			t.Errorf("hub call %d = %+v, want name=%s session=%s assistant=false", i, p, onePasswordReadTools[i], agentSession)
		}
	}
}

// The per-machine switch of the 1Password CLI guard (#25340): node.configure op_guard false keeps a marker under the
// node's op-guard directory, and while it is there no layer of the guard applies.

func withOpGuardOS(t *testing.T, guard, gate string) {
	t.Helper()
	oldGuard, oldGate := opGuardOS, opGateOS
	opGuardOS, opGateOS = guard, gate
	t.Cleanup(func() { opGuardOS, opGateOS = oldGuard, oldGate })
}

func hasEnvKey(env []string, key string) bool {
	return slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, key+"=") })
}

// By default (no marker) every layer applies: the environment, the shim on PATH, the inline prefix and the gate.
func TestOpGuardOnByDefault(t *testing.T) {
	withOpGuardOS(t, "darwin", "darwin")
	t.Setenv(opServiceAccountEnv, "")
	nodeDir := t.TempDir()

	if opGuardAllowed(nodeDir) || !opGuardActive(nodeDir) {
		t.Fatalf("a node never told: allowed %t, active %t; want the guard on", opGuardAllowed(nodeDir), opGuardActive(nodeDir))
	}
	env := withOpGuardEnv([]string{"PATH=/usr/bin:/bin"}, nodeDir)
	if !slices.Contains(env, opBiometricUnlockEnv+"=false") || !slices.Contains(env, opConfigDirEnv+"="+opGuardConfigDir(nodeDir)) {
		t.Fatalf("guard variables missing: %v", env)
	}
	if got := envValue(env, "PATH"); !strings.HasPrefix(got, opGuardBinDir(nodeDir)+string(os.PathListSeparator)) {
		t.Fatalf("PATH = %q, want the shim directory first", got)
	}
	if got := startShellEnvFor(nodeDir); !hasEnvKey(got, opBiometricUnlockEnv) || !hasEnvKey(got, opConfigDirEnv) {
		t.Fatalf("start tab environment lacks the guard: %v", got)
	}
	if p := opGuardCommandPrefix(nodeDir, shellQuote, false); !strings.Contains(p, opBiometricUnlockEnv+"=false") ||
		!strings.Contains(p, "PATH=") {
		t.Fatalf("inline prefix = %q, want the guard", p)
	}
	if _, err := os.Stat(opGuardShimPath(nodeDir)); err != nil {
		t.Fatalf("shim not written: %v", err)
	}
	if why := opBashVerdictOn(nodeDir, "op vault list"); why == "" {
		t.Fatal("the PreToolUse gate let op vault list through with the guard on")
	}
}

// Off on this machine: no environment, no shim on PATH, no inline prefix, and the gate lets op through. On again
// restores every layer. A user's own OP_CONFIG_DIR / PATH are left as they were.
func TestOpGuardSwitchOffAndOn(t *testing.T) {
	withOpGuardOS(t, "darwin", "darwin")
	t.Setenv(opServiceAccountEnv, "")
	n, _ := testNode(t)
	nodeDir := n.dir

	n.setOpGuard(false)
	if !opGuardAllowed(nodeDir) || opGuardActive(nodeDir) {
		t.Fatalf("after op_guard false: allowed %t, active %t", opGuardAllowed(nodeDir), opGuardActive(nodeDir))
	}
	if fi, err := os.Stat(opGuardAllowPath(nodeDir)); err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("marker: %v %v", fi, err)
	}
	in := []string{"PATH=/usr/bin:/bin", opConfigDirEnv + "=/home/me/.config/op"}
	if got := withOpGuardEnv(in, nodeDir); !slices.Equal(got, in) {
		t.Fatalf("withOpGuardEnv changed the environment with the guard off: %v", got)
	}
	if got := opGuardEnvList(nodeDir); got != nil {
		t.Fatalf("opGuardEnvList = %v, want none", got)
	}
	if got := startShellEnvFor(nodeDir); hasEnvKey(got, opBiometricUnlockEnv) || hasEnvKey(got, opConfigDirEnv) {
		t.Fatalf("start tab environment still guarded: %v", got)
	}
	if p := opGuardCommandPrefix(nodeDir, shellQuote, false); p != "" {
		t.Fatalf("inline prefix = %q, want none", p)
	}
	if why := opBashVerdictOn(nodeDir, "op vault list && op read op://v/i/f"); why != "" {
		t.Fatalf("the gate refused op with the guard off: %s", why)
	}
	if why := opBashVerdict("op vault list"); why == "" {
		t.Fatal("opBashVerdict itself must stay strict (the Lark inbox read-only fast path uses it)")
	}

	n.setOpGuard(false) // again: no change
	if !opGuardAllowed(nodeDir) {
		t.Fatal("a repeated op_guard false lost the marker")
	}
	n.setOpGuard(true)
	if opGuardAllowed(nodeDir) || !opGuardActive(nodeDir) {
		t.Fatal("op_guard true did not restore the guard")
	}
	if got := withOpGuardEnv(nil, nodeDir); !slices.Contains(got, opBiometricUnlockEnv+"=false") {
		t.Fatalf("guard variables missing after op_guard true: %v", got)
	}
	if why := opBashVerdictOn(nodeDir, "op vault list"); why == "" {
		t.Fatal("the gate let op through after op_guard true")
	}
}

// Only a regular file is the marker: a directory or a link in its place keeps the guard on, and turning the guard off
// replaces it with the file.
func TestOpGuardMarkerMustBeRegularFile(t *testing.T) {
	withOpGuardOS(t, "darwin", "darwin")
	nodeDir := t.TempDir()
	if err := os.MkdirAll(opGuardAllowPath(nodeDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if opGuardAllowed(nodeDir) {
		t.Fatal("a directory counted as the marker")
	}
	if err := os.Remove(opGuardAllowPath(nodeDir)); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, opGuardAllowPath(nodeDir)); err != nil {
		if runtime.GOOS != "windows" { // an account there may not be allowed to create links
			t.Fatal(err)
		}
	} else if opGuardAllowed(nodeDir) {
		t.Fatal("a link counted as the marker")
	}
	if err := setOpGuardAllowed(nodeDir, true); err != nil {
		t.Fatal(err)
	}
	if !opGuardAllowed(nodeDir) {
		t.Fatal("turning the guard off did not replace the link with the marker")
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("the link's target was touched: %v", err)
	}
	if err := setOpGuardAllowed("relative/dir", true); err != nil || opGuardAllowed("relative/dir") {
		t.Fatalf("a relative node directory: %v", err)
	}
}

// node.configure carries the switch; a call that says nothing of it (an older hub, another setting) keeps the last
// choice, and the node keeps it across a restart (the marker) until the hub says again.
func TestNodeConfigureOpGuard(t *testing.T) {
	withOpGuardOS(t, "darwin", "darwin")
	n, _ := testNode(t)
	if _, err := request(t, n, "node.configure", map[string]any{"op_guard": false}); err != nil {
		t.Fatal(err)
	}
	if !opGuardAllowed(n.dir) {
		t.Fatal("node.configure op_guard false did not turn the guard off")
	}
	if _, err := request(t, n, "node.configure", map[string]any{"claude_live_replies": true}); err != nil {
		t.Fatal(err)
	}
	if !opGuardAllowed(n.dir) {
		t.Fatal("a node.configure without op_guard changed it")
	}
	// A new node process on the same directory, before the hub's word: the owner's choice stands.
	if err := writeGeneratedFiles(n.dir, nil); err != nil {
		t.Fatal(err)
	}
	if !opGuardAllowed(n.dir) {
		t.Fatal("writing the generated config at startup dropped the owner's choice")
	}
	if _, err := request(t, n, "node.configure", map[string]any{"op_guard": true}); err != nil {
		t.Fatal(err)
	}
	if opGuardAllowed(n.dir) {
		t.Fatal("node.configure op_guard true did not turn the guard on")
	}
}

// The Claude Code PreToolUse hook (in the node) follows the switch at once.
func TestOpGuardSwitchReachesPreToolUseHook(t *testing.T) {
	withOpGuardOS(t, "darwin", "darwin")
	t.Setenv(opServiceAccountEnv, "")
	n := codexTestNode(t)
	withFakeHub(t, n)
	const agent = "44444444-4444-4444-8444-444444444444"
	hook := func(command string) string {
		t.Helper()
		input, _ := json.Marshal(map[string]string{"command": command})
		raw, _ := json.Marshal(hookInput{HookEventName: "PreToolUse", SessionID: agent, ToolName: "Bash", ToolUseID: "toolu_1",
			ToolInput: input})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		out, err := n.handleHook(ctx, sockRequest{Input: raw, Attempt: "a1"})
		if err != nil {
			t.Fatal(err)
		}
		if out == nil {
			return ""
		}
		b, _ := json.Marshal(out)
		return string(b)
	}
	if out := hook("op vault list"); !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "1Password") {
		t.Fatalf("guard on: op vault list must be denied: %s", out)
	}
	n.setOpGuard(false)
	if out := hook("op vault list"); strings.Contains(out, "1Password CLI") || strings.Contains(out, "could not follow") {
		t.Fatalf("guard off: the op gate still refused: %s", out)
	}
	n.setOpGuard(true)
	if out := hook("op vault list"); !strings.Contains(out, `"permissionDecision":"deny"`) {
		t.Fatalf("guard back on: op vault list must be denied again: %s", out)
	}
}

// A session started while the guard was on keeps the shim on its PATH and the guard variables in its environment;
// once the owner turns the guard off, the shim hands every call to the real op without the guard's variables (a
// user's own OP_CONFIG_DIR stays), and on again it refuses again.
func TestOpGuardShimFollowsSwitchInRunningSession(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh shim")
	}
	withOpGuardOS(t, runtime.GOOS, runtime.GOOS)
	nodeDir := t.TempDir()
	if err := ensureOpGuard(nodeDir); err != nil {
		t.Fatal(err)
	}
	realBin := t.TempDir()
	fakeProgram(t, filepath.Join(realBin, "op"), `
printf 'ARGS=%s|BIO=%s|CFG=%s\n' "$*" "${OP_BIOMETRIC_UNLOCK_ENABLED-unset}" "${OP_CONFIG_DIR-unset}"
`)
	guarded := withOpGuardEnv([]string{"HOME=" + t.TempDir(), "PATH=" + realBin + ":/usr/bin:/bin"}, nodeDir)
	run := func(env []string, args ...string) (string, error) {
		t.Helper()
		cmd := exec.Command(opGuardShimPath(nodeDir), args...) // what `op` resolves to on this PATH
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	if out, err := run(guarded, "vault", "list"); err == nil || !strings.Contains(out, "Refused") {
		t.Fatalf("guard on: shim must refuse: %v %s", err, out)
	}
	if err := setOpGuardAllowed(nodeDir, true); err != nil {
		t.Fatal(err)
	}
	out, err := run(guarded, "vault", "list")
	if err != nil || !strings.Contains(out, "ARGS=vault list|BIO=unset|CFG=unset") {
		t.Fatalf("guard off: shim must hand over to the real op without the guard variables: %v %s", err, out)
	}
	own := filepath.Join(t.TempDir(), "my-op-config")
	if err := os.MkdirAll(own, 0o700); err != nil {
		t.Fatal(err)
	}
	mine := append(withoutEnv(guarded, []string{opConfigDirEnv}), opConfigDirEnv+"="+own)
	if out, err := run(mine, "whoami"); err != nil || !strings.Contains(out, "CFG="+own) {
		t.Fatalf("guard off: a user's own OP_CONFIG_DIR must stay: %v %s", err, out)
	}
	if err := setOpGuardAllowed(nodeDir, false); err != nil {
		t.Fatal(err)
	}
	if out, err := run(guarded, "read", "op://v/i/f"); err == nil || !strings.Contains(out, "Refused") {
		t.Fatalf("guard back on: shim must refuse: %v %s", err, out)
	}
}

// The switch never reaches the node's own process or its extensions: their environment has no guard either way.
func TestOpGuardSwitchLeavesNodeProcessAlone(t *testing.T) {
	withOpGuardOS(t, "darwin", "darwin")
	// The test may itself run in a session Persona started (with the guard): start from a clean environment.
	t.Setenv(opBiometricUnlockEnv, "")
	os.Unsetenv(opBiometricUnlockEnv)
	t.Setenv("PATH", "/usr/bin:/bin")
	n, _ := testNode(t)
	for _, on := range []bool{true, false} {
		n.setOpGuard(on)
		if v, ok := os.LookupEnv(opBiometricUnlockEnv); ok {
			t.Fatalf("op_guard %t set %s=%s in the node's own process", on, opBiometricUnlockEnv, v)
		}
		if strings.Contains(os.Getenv("PATH"), opGuardBinDir(n.dir)) {
			t.Fatalf("op_guard %t put the shim on the node's own PATH", on)
		}
	}
}
