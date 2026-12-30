//go:build !windows

package codexdesktop

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

const codexThreadQueueHelp = "Usage: codex queue --thread <THREAD> --message <TEXT> --client-user-message-id <ID>"

func useBundledCLIs(t *testing.T, clis ...string) {
	t.Helper()
	bundled, writer, env, prepare, kill := BundledCodexCLIs, CodexQueueDesktopWriter, DesktopSeedEnv, PrepareDesktopChild, KillGroupOnCancel
	t.Cleanup(func() {
		BundledCodexCLIs, CodexQueueDesktopWriter, DesktopSeedEnv, PrepareDesktopChild, KillGroupOnCancel = bundled, writer, env, prepare, kill
	})
	DesktopSeedEnv = func(env []string) []string { return env }
	PrepareDesktopChild, KillGroupOnCancel = func(*exec.Cmd) {}, func(*exec.Cmd) {}
	BundledCodexCLIs = func() []string { return clis }
}

// The node registers the directory ~/.codex links to: it is still the default profile, whose queue a bundle can open.
func TestCodexNativeQueueOfALinkedDefaultHome(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	target, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, ".codex")); err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\nprintf '%s\\n' '"+codexThreadQueueHelp+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	useBundledCLIs(t, cli)
	scan := ScanCodexProcesses
	ScanCodexProcesses = func() []Process { return nil } // no desktop runs: only the default profile's queue opens
	t.Cleanup(func() { ScanCodexProcesses = scan })
	if got := CodexDesktopQueueCLI(target); got != cli {
		t.Fatalf("queue CLI of the linked default home = %q, want %q", got, cli)
	}
	if !codexQueueDefaultHome(target, root) {
		t.Fatal("the directory ~/.codex links to is not taken for the default home")
	}
}

func TestCodexNativeQueueDiscoveryTriesNextBundleAndReusesFailedProbe(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	home := filepath.Join(root, ".codex")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	preferred := filepath.Join(t.TempDir(), "codex")
	script := `#!/bin/sh
printf 'preferred probe\n' >> "$CODEX_HOME/help-probes"
if [ ! -f "$CODEX_HOME/ready" ]; then exit 1; fi
printf '%s\n' ` + "'" + codexThreadQueueHelp + "'" + "\n"
	if err := os.WriteFile(preferred, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "codex")
	script = "#!/bin/sh\nprintf 'probe\\n' >> \"$CODEX_HOME/help-probes\"\nprintf '%s\\n' '" + codexThreadQueueHelp + "'\n"
	if err := os.WriteFile(other, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	useBundledCLIs(t, preferred, other)
	for range 2 {
		if got := CodexDesktopQueueCLI(home); got != other {
			t.Fatalf("queue CLI = %q, want the second bundle %q", got, other)
		}
	}
	probes, err := os.ReadFile(filepath.Join(home, "help-probes"))
	if err != nil || string(probes) != "preferred probe\nprobe\n" {
		t.Fatalf("unexpected probe attempts %q, %v", probes, err)
	}
	if err := os.WriteFile(filepath.Join(home, "ready"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	queueBuild.Lock()
	key := preferred + "\x00" + home
	last := queueBuild.byHome[key]
	last.retryAt = time.Now().Add(-time.Second)
	queueBuild.byHome[key] = last
	queueBuild.Unlock()
	if got := CodexDesktopQueueCLI(home); got != preferred {
		t.Fatalf("queue CLI after probe expiry = %q, want %q", got, preferred)
	}

	app := filepath.Join(t.TempDir(), "ChatGPT.app")
	if err := os.Symlink(filepath.Dir(other), app); err != nil {
		t.Fatal(err)
	}
	ownerCLI := filepath.Join(app, "codex")
	BundledCodexCLIs = func() []string { return []string{preferred, ownerCLI} }
	CodexQueueDesktopWriter = func(_ context.Context, bundle string, src Source) bool { return src.home == home && bundle == app }
	if got := codexQueueThreadCLI(t.Context(), preferred, Source{home: home, thread: newUUID()}); got != ownerCLI {
		t.Fatalf("queue CLI = %q, want owning bundle %q", got, ownerCLI)
	}
}
