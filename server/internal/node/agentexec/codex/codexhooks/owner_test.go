package codexhooks

import (
	"bytes"
	"encoding/json"
	"log"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/testhome"
)

// ownerSock is where the node for dir listens, written independently of the production path
// helper so a wrong path there cannot make the ownership tests pass by themselves.
func ownerSock(dir string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(dir, "run", "sock", "node.sock")
	}
	return filepath.Join(dir, "node.sock")
}

func ownerCmd(dir string) string { return CommandLine(dir, "personad") }

func writeOwnerHooks(t *testing.T, command, launcher string) (string, []byte) {
	t.Helper()
	body := []byte(fillHooks(hooksTemplate, command, launcher))
	path := filepath.Join(t.TempDir(), "hooks.json")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return path, body
}

// listenOwner leaves a listening node socket in dir, or a stale entry with no listener.
func listenOwner(t *testing.T, dir string, stale bool) {
	t.Helper()
	path := ownerSock(dir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	if stale {
		if u, ok := ln.(*net.UnixListener); ok {
			u.SetUnlinkOnClose(false)
		}
	} else {
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				_ = c.Close()
			}
		}()
	}
	t.Cleanup(func() { _ = ln.Close() })
	if stale {
		_ = ln.Close()
		if _, err := os.Stat(path); err != nil {
			t.Skipf("this platform removes a closed socket entry: %v", err)
		}
	}
}

func captureOwnerLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	writer, flags, prefix := log.Writer(), log.Flags(), log.Prefix()
	log.SetOutput(&logs)
	log.SetFlags(0)
	log.SetPrefix("")
	t.Cleanup(func() { log.SetOutput(writer); log.SetFlags(flags); log.SetPrefix(prefix) })
	return &logs
}

func replaceOwnerCommand(t *testing.T, body []byte, from, to string) []byte {
	t.Helper()
	quotedFrom, _ := MarshalPlain(from)
	quotedTo, _ := MarshalPlain(to)
	old := []byte(`"command":` + string(quotedFrom))
	if !bytes.Contains(body, old) {
		t.Fatalf("command %q is not in the fixture", from)
	}
	return bytes.Replace(body, old, []byte(`"command":`+string(quotedTo)), 1)
}

func readOwnerHooks(t *testing.T, path string) []byte {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// assertTakenOver checks the result: valid JSON, exactly one Persona handler per event and all
// on ownCommand, the user's handler still present, and no previous owner directory left.
func assertTakenOver(t *testing.T, path, ownCommand string, previousDirs ...string) {
	t.Helper()
	body := readOwnerHooks(t, path)
	if !json.Valid(body) || !bytes.Contains(body, []byte(`user-hook --tag codex-hook`)) {
		t.Fatalf("hooks.json lost valid JSON or the user's handler:\n%s", body)
	}
	quoted, _ := MarshalPlain(ownCommand)
	if n := bytes.Count(body, []byte(`"command": `+string(quoted))); n != len(Events) {
		t.Fatalf("%d Persona handlers use %q, want %d:\n%s", n, ownCommand, len(Events), body)
	}
	if n := bytes.Count(body, []byte(`"timeout": `)); n != len(Events) {
		t.Fatalf("%d Persona handlers remain, want %d:\n%s", n, len(Events), body)
	}
	for _, dir := range previousDirs {
		if bytes.Contains(body, []byte(dir)) {
			t.Fatalf("previous owner directory %q is still present:\n%s", dir, body)
		}
	}
}

func TestInstallHooksLeavesTheNodeUsingThemAlone(t *testing.T) {
	own, other := filepath.Join(testhome.ShortTempDir(t), "own"), filepath.Join(testhome.ShortTempDir(t), "other")
	launcher := ownerCmd(own)
	path, body := writeOwnerHooks(t, ownerCmd(other), launcher)
	listenOwner(t, other, false)
	logs := captureOwnerLog(t)

	if changed, err := InstallHooks(path, launcher); err != nil || changed {
		t.Fatalf("InstallHooks = %v, %v; want no change while the other node listens", changed, err)
	}
	if after := readOwnerHooks(t, path); !bytes.Equal(after, body) {
		t.Fatalf("hooks.json changed byte for byte:\nbefore: %s\nafter:  %s", body, after)
	}
	if backups, _ := filepath.Glob(path + ".persona-bak-*"); len(backups) != 0 {
		t.Fatalf("a backup was written for an untouched file: %v", backups)
	}
	if got := logs.String(); !strings.Contains(got, filepath.Dir(path)) || !strings.Contains(got, other) {
		t.Fatalf("log %q does not name the Codex home and the owner data directory", got)
	}
}

func TestInstallHooksTakesOverWhenTheOtherNodeIsNotListening(t *testing.T) {
	for _, stale := range []bool{false, true} {
		name := "no socket"
		if stale {
			name = "stale socket file"
		}
		t.Run(name, func(t *testing.T) {
			own, other := filepath.Join(testhome.ShortTempDir(t), "own"), filepath.Join(testhome.ShortTempDir(t), "other")
			if err := os.MkdirAll(other, 0o700); err != nil { // the directory alone is not a running node
				t.Fatal(err)
			}
			if stale {
				listenOwner(t, other, true)
			}
			launcher := ownerCmd(own)
			path, _ := writeOwnerHooks(t, ownerCmd(other), launcher)

			if changed, err := InstallHooks(path, launcher); err != nil || !changed {
				t.Fatalf("InstallHooks = %v, %v; want takeover", changed, err)
			}
			assertTakenOver(t, path, ownerCmd(own), other)
			if changed, err := InstallHooks(path, launcher); err != nil || changed {
				t.Fatalf("repeated InstallHooks = %v, %v", changed, err)
			}
		})
	}
}

func TestInstallHooksLeavesItsOwnCommandsAlone(t *testing.T) {
	own := filepath.Join(testhome.ShortTempDir(t), "own")
	launcher := ownerCmd(own)
	path, body := writeOwnerHooks(t, launcher, launcher)
	listenOwner(t, own, false)

	if changed, err := InstallHooks(path, launcher); err != nil || changed {
		t.Fatalf("InstallHooks = %v, %v; want no change for our own hooks", changed, err)
	}
	if after := readOwnerHooks(t, path); !bytes.Equal(after, body) {
		t.Fatalf("our own hooks were rewritten:\nbefore: %s\nafter:  %s", body, after)
	}
}

func TestInstallHooksTakesOverMixedOrUnreadableOwners(t *testing.T) {
	for _, tc := range []struct{ name, edit string }{
		{name: "two other data directories", edit: "second"},
		{name: "own and other data directories", edit: "own"},
		{name: "a handler without a data directory", edit: "bare"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			own := filepath.Join(testhome.ShortTempDir(t), "own")
			other, second := filepath.Join(testhome.ShortTempDir(t), "other"), filepath.Join(testhome.ShortTempDir(t), "second")
			listenOwner(t, other, false)
			listenOwner(t, second, false)
			launcher := ownerCmd(own)
			commands := map[string]string{"second": ownerCmd(second), "own": ownerCmd(own), "bare": "personad codex-hook"}
			path, body := writeOwnerHooks(t, ownerCmd(other), launcher)
			body = replaceOwnerCommand(t, body, ownerCmd(other), commands[tc.edit])
			if err := os.WriteFile(path, body, 0o600); err != nil {
				t.Fatal(err)
			}

			if changed, err := InstallHooks(path, launcher); err != nil || !changed {
				t.Fatalf("InstallHooks = %v, %v; want takeover", changed, err)
			}
			assertTakenOver(t, path, ownerCmd(own), other)
		})
	}
}
