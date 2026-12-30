//go:build !windows

package codexwrapper_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexwrapper"
)

// pnpmShim lays out what `pnpm add -g @openai/codex` leaves: the shim the named pnpm wrote (testdata/codex_wrappers)
// in dir, and the codex.js it runs, here a minimal executable. Both paths are returned.
func pnpmShim(t *testing.T, dir, name string) (shim, script string) {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", "codex_wrappers", name))
	if err != nil {
		t.Fatal(err)
	}
	rel := regexp.MustCompile(`(\.\./)?global/[^'"]*/node_modules/@openai/codex/bin/codex\.js`).FindString(string(body))
	shim, script = filepath.Join(dir, "codex"), filepath.Join(dir, rel)
	for path, text := range map[string]string{shim: string(body), script: "#!/bin/sh\n"} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return shim, script
}

func TestPnpmCodexTargetReadsRealShims(t *testing.T) {
	for _, name := range []string{"pnpm-9.sh", "pnpm-10.sh", "pnpm-12.sh"} {
		shim, script := pnpmShim(t, filepath.Join(t.TempDir(), "pnpm"), name)
		if got := codexwrapper.PnpmCodexTarget(shim); got != script {
			t.Errorf("%s: PnpmCodexTarget = %q, want %q", name, got, script)
		}
	}
	// Without NODE_PATH, as pnpm writes it with extend-node-path=false.
	shim, script := pnpmShim(t, filepath.Join(t.TempDir(), "pnpm"), "pnpm-10.sh")
	body, _ := os.ReadFile(shim)
	short := regexp.MustCompile(`(?s)if \[ -z "\$NODE_PATH".*?\nfi\n`).ReplaceAllString(string(body), "")
	if err := os.WriteFile(shim, []byte(short), 0o700); err != nil || strings.Contains(short, "NODE_PATH") {
		t.Fatal(err, short)
	}
	if got := codexwrapper.PnpmCodexTarget(shim); got != script {
		t.Errorf("no NODE_PATH: PnpmCodexTarget = %q, want %q", got, script)
	}
}

// One change to a real shim, and it is an unknown script again.
func TestPnpmCodexTargetRefusesAnythingElse(t *testing.T) {
	const run = `/bin/codex.js" "$@"`
	for name, edit := range map[string]func(string) string{
		"argument before": func(s string) string { return strings.ReplaceAll(s, run, `/bin/codex.js" --search "$@"`) },
		"remote in one branch": func(s string) string {
			return strings.Replace(s, run, `/bin/codex.js" --remote ws://example.invalid "$@"`, 1)
		},
		"argument after":     func(s string) string { return strings.ReplaceAll(s, run, run+` "$X"`) },
		"unquoted arguments": func(s string) string { return strings.ReplaceAll(s, run, `/bin/codex.js" $@`) },
		"node option":        func(s string) string { return strings.ReplaceAll(s, "exec node  ", "exec node --require ./x.js ") },
		"another node":       func(s string) string { return strings.ReplaceAll(s, "exec node  ", "exec /opt/node ") },
		"another script":     func(s string) string { return strings.Replace(s, run, `/bin/other.js" "$@"`, 1) },
		"environment":        func(s string) string { return strings.Replace(s, "\nbasedir=", "\nexport CODEX_HOME=/x\nbasedir=", 1) },
		"plain assignment":   func(s string) string { return strings.Replace(s, "\nbasedir=", "\nCODEX_HOME=/x\nbasedir=", 1) },
		"for the call":       func(s string) string { return strings.ReplaceAll(s, "  exec ", "  CODEX_HOME=/x exec ") },
		"PATH":               func(s string) string { return strings.Replace(s, "\nbasedir=", "\nPATH=/x\nbasedir=", 1) },
		"fixed folder":       func(s string) string { return strings.Replace(s, "\nif [ -x", "\nbasedir=/x\nif [ -x", 1) },
		"env file":           func(s string) string { return strings.Replace(s, "\nbasedir=", "\n. ~/.env\nbasedir=", 1) },
		"command before":     func(s string) string { return strings.Replace(s, "\nbasedir=", "\ntouch x\nbasedir=", 1) },
		"command through": func(s string) string {
			return strings.Replace(s, "\nbasedir=", "\ncommand codex --remote x\nbasedir=", 1)
		},
		"command after":    func(s string) string { return s + "touch x\n" },
		"writes a file":    func(s string) string { return strings.Replace(s, "\nbasedir=", "\necho x > y\nbasedir=", 1) },
		"another variable": func(s string) string { return strings.Replace(s, "\nbasedir=", "\nbasedir=$HOME\nbasedir=", 1) },
		"function":         func(s string) string { return strings.Replace(s, "\nbasedir=", "\necho() { codex; }\nbasedir=", 1) },
		"another shell":    func(s string) string { return strings.Replace(s, "#!/bin/sh", "#!/bin/bash", 1) },
		"no final else": func(s string) string {
			return regexp.MustCompile(`(?s)\nelse\n  exec node.*`).ReplaceAllString(s, "\nfi\n")
		},
		"two commands together": func(s string) string { return strings.Replace(s, "\n  exec node", "\n  echo x\n  exec node", 1) },
	} {
		shim, _ := pnpmShim(t, filepath.Join(t.TempDir(), "pnpm"), "pnpm-10.sh")
		body, err := os.ReadFile(shim)
		if err != nil {
			t.Fatal(err)
		}
		edited := edit(string(body))
		if edited == string(body) {
			t.Fatalf("%s: the edit changed nothing", name)
		}
		if err := os.WriteFile(shim, []byte(edited), 0o700); err != nil {
			t.Fatal(err)
		}
		if got := codexwrapper.PnpmCodexTarget(shim); got != "" {
			t.Errorf("%s: PnpmCodexTarget = %q", name, got)
		}
	}

	shim, script := pnpmShim(t, filepath.Join(t.TempDir(), "pnpm"), "pnpm-12.sh")
	if err := os.Chmod(script, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := codexwrapper.PnpmCodexTarget(shim); got != "" {
		t.Errorf("codex.js not executable: %q", got)
	}
	if err := os.Remove(script); err != nil {
		t.Fatal(err)
	}
	if got := codexwrapper.PnpmCodexTarget(shim); got != "" {
		t.Errorf("codex.js not there: %q", got)
	}
}
