package secgate

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/osproc"
)

func withOpGuardOS(t *testing.T, name string) {
	t.Helper()
	old := opGuardOS
	opGuardOS = name
	t.Cleanup(func() { opGuardOS = old })
}

func writeProgram(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// guardedEnv is the environment of a session started with the guard on: the shim first on PATH, the variables set.
func guardedEnv(t *testing.T, nodeDir, realBin string) []string {
	t.Helper()
	return append(OpGuardEnvList(nodeDir), "HOME="+t.TempDir(), "PATH="+OpGuardBinDir(nodeDir)+":"+realBin+":/usr/bin:/bin")
}

// TestOpGuardShimBlocksInteractiveAndAllowsSafe verifies the PATH shim blocks interactive op commands but delegates --version and whoami.
func TestOpGuardShimBlocksInteractiveAndAllowsSafe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh shim")
	}
	nodeDir := t.TempDir()
	if err := EnsureOpGuard(nodeDir); err != nil {
		t.Fatal(err)
	}
	realBin := t.TempDir()
	logFile := filepath.Join(t.TempDir(), "real-op.log")
	writeProgram(t, filepath.Join(realBin, "op"), `
printf 'ARGS=%s|BIO=%s|CFG=%s\n' "$*" "${OP_BIOMETRIC_UNLOCK_ENABLED-unset}" "${OP_CONFIG_DIR-unset}" >>`+osproc.ShellQuote(logFile)+`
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

	env := guardedEnv(t, nodeDir, realBin)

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
		cmd := exec.Command(OpGuardShimPath(nodeDir), args...)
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
		cmd := exec.Command(OpGuardShimPath(nodeDir), arg)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil || strings.TrimSpace(string(out)) != "2.39.0" {
			t.Fatalf("op %s: err=%v out=%q", arg, err, out)
		}
	}
	whoamiCmd := exec.Command(OpGuardShimPath(nodeDir), "whoami")
	whoamiCmd.Env = env
	whoamiOut, whoamiErr := whoamiCmd.CombinedOutput()
	if whoamiErr == nil || !strings.Contains(string(whoamiOut), "not signed in") {
		t.Fatalf("op whoami under disabled desktop integration: err=%v out=%q", whoamiErr, whoamiOut)
	}
	logged, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read real op log: %v", err)
	}
	wantCfg := OpGuardConfigDir(nodeDir)
	for _, line := range strings.Split(strings.TrimSpace(string(logged)), "\n") {
		if !strings.Contains(line, "BIO=false") || !strings.Contains(line, "CFG="+wantCfg) {
			t.Errorf("delegated real op missed guard env: %s", line)
		}
	}
}

// The per-machine switch (#25340): on until the owner turns it off; off takes every layer away, and on again restores
// them.
func TestOpGuardSwitchOffAndOn(t *testing.T) {
	withOpGuardOS(t, "darwin")
	nodeDir := t.TempDir()
	check := func(when string, on bool) {
		t.Helper()
		if OpGuardAllowed(nodeDir) == on || OpGuardActive(nodeDir) != on {
			t.Fatalf("%s: allowed %t, active %t; want the guard on: %t", when, OpGuardAllowed(nodeDir), OpGuardActive(nodeDir), on)
		}
		var env []string
		if on {
			env = []string{OpBiometricUnlockEnv + "=false", OpConfigDirEnv + "=" + OpGuardConfigDir(nodeDir)}
		}
		if got := OpGuardEnvList(nodeDir); !slices.Equal(got, env) {
			t.Fatalf("%s: environment %v, want %v", when, got, env)
		}
		prefix := OpGuardCommandPrefix(nodeDir, osproc.ShellQuote, false)
		if on != (strings.Contains(prefix, OpBiometricUnlockEnv+"=false") && strings.Contains(prefix, "PATH=")) || !on && prefix != "" {
			t.Fatalf("%s: inline prefix %q", when, prefix)
		}
	}
	check("a node never told", true)
	if _, err := os.Stat(OpGuardShimPath(nodeDir)); err != nil {
		t.Fatalf("shim not written: %v", err)
	}
	for _, allow := range []bool{true, true, false, false} { // a repeated choice changes nothing
		if err := SetOpGuardAllowed(nodeDir, allow); err != nil {
			t.Fatal(err)
		}
		check("after a choice", !allow)
		if fi, err := os.Stat(OpGuardAllowPath(nodeDir)); allow && (err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
			t.Fatalf("marker: %v %v", fi, err)
		}
	}
	withOpGuardOS(t, "windows")
	if OpGuardActive(nodeDir) || OpGuardEnvList(nodeDir) != nil {
		t.Fatal("the guard has no layer on Windows")
	}
}

// Only a regular file is the marker: a directory or a link in its place keeps the guard on, and turning the guard off
// replaces it with the file.
func TestOpGuardMarkerMustBeRegularFile(t *testing.T) {
	withOpGuardOS(t, "darwin")
	nodeDir := t.TempDir()
	if err := os.MkdirAll(OpGuardAllowPath(nodeDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if OpGuardAllowed(nodeDir) {
		t.Fatal("a directory counted as the marker")
	}
	if err := os.Remove(OpGuardAllowPath(nodeDir)); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, OpGuardAllowPath(nodeDir)); err != nil {
		if runtime.GOOS != "windows" { // an account there may not be allowed to create links
			t.Fatal(err)
		}
	} else if OpGuardAllowed(nodeDir) {
		t.Fatal("a link counted as the marker")
	}
	if err := SetOpGuardAllowed(nodeDir, true); err != nil {
		t.Fatal(err)
	}
	if !OpGuardAllowed(nodeDir) {
		t.Fatal("turning the guard off did not replace the link with the marker")
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("the link's target was touched: %v", err)
	}
	if err := SetOpGuardAllowed("relative/dir", true); err != nil || OpGuardAllowed("relative/dir") {
		t.Fatalf("a relative node directory: %v", err)
	}
}

// A session started while the guard was on keeps the shim on its PATH and the guard variables in its environment;
// once the owner turns the guard off, the shim hands every call to the real op without the guard's variables (a
// user's own OP_CONFIG_DIR stays), and on again it refuses again.
func TestOpGuardShimFollowsSwitchInRunningSession(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh shim")
	}
	nodeDir := t.TempDir()
	if err := EnsureOpGuard(nodeDir); err != nil {
		t.Fatal(err)
	}
	realBin := t.TempDir()
	writeProgram(t, filepath.Join(realBin, "op"), `
printf 'ARGS=%s|BIO=%s|CFG=%s\n' "$*" "${OP_BIOMETRIC_UNLOCK_ENABLED-unset}" "${OP_CONFIG_DIR-unset}"
`)
	guarded := guardedEnv(t, nodeDir, realBin)
	run := func(env []string, args ...string) (string, error) {
		t.Helper()
		cmd := exec.Command(OpGuardShimPath(nodeDir), args...) // what `op` resolves to on this PATH
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	if out, err := run(guarded, "vault", "list"); err == nil || !strings.Contains(out, "Refused") {
		t.Fatalf("guard on: shim must refuse: %v %s", err, out)
	}
	if err := SetOpGuardAllowed(nodeDir, true); err != nil {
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
	mine := append(slices.Clone(guarded), OpConfigDirEnv+"="+own) // the last one wins
	if out, err := run(mine, "whoami"); err != nil || !strings.Contains(out, "CFG="+own) {
		t.Fatalf("guard off: a user's own OP_CONFIG_DIR must stay: %v %s", err, out)
	}
	if err := SetOpGuardAllowed(nodeDir, false); err != nil {
		t.Fatal(err)
	}
	if out, err := run(guarded, "read", "op://v/i/f"); err == nil || !strings.Contains(out, "Refused") {
		t.Fatalf("guard back on: shim must refuse: %v %s", err, out)
	}
}

// The switch never reaches the node's own process: its environment has no guard either way.
func TestOpGuardSwitchLeavesNodeProcessAlone(t *testing.T) {
	withOpGuardOS(t, "darwin")
	// The test may itself run in a session Persona started (with the guard): start from a clean environment.
	t.Setenv(OpBiometricUnlockEnv, "")
	os.Unsetenv(OpBiometricUnlockEnv)
	t.Setenv("PATH", "/usr/bin:/bin")
	nodeDir := t.TempDir()
	for _, allow := range []bool{false, true} {
		if err := SetOpGuardAllowed(nodeDir, allow); err != nil {
			t.Fatal(err)
		}
		_ = OpGuardEnvList(nodeDir)
		if v, ok := os.LookupEnv(OpBiometricUnlockEnv); ok || strings.Contains(os.Getenv("PATH"), OpGuardBinDir(nodeDir)) {
			t.Fatalf("allow %t changed the node's own process: %s=%q, PATH=%s", allow, OpBiometricUnlockEnv, v, os.Getenv("PATH"))
		}
	}
}
