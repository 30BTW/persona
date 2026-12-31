//go:build !windows

package codexdesktop

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A slow `codex queue --help` probe for one profile must not hold the shared cache lock across the child
// process: a cold probe and a cached hit for another home finish while the first probe is still running.
func TestQueueHelpDoesNotBlockOtherHomes(t *testing.T) {
	dir := t.TempDir()
	homeA := filepath.Join(dir, "home-a")
	homeB := filepath.Join(dir, "home-b")
	started := filepath.Join(dir, "started")
	release := filepath.Join(dir, "release")
	cli := filepath.Join(dir, "codex")
	useBundledCLIs(t, cli)
	script := fmt.Sprintf(`#!/bin/sh
if [ "$CODEX_HOME" = "%s" ]; then
  echo started > "%s"
  while [ ! -f "%s" ]; do sleep 0.01; done
fi
printf '%%s\n' '%s'
`, homeA, started, release, codexThreadQueueHelp)
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	type probeResult struct {
		help string
		err  error
	}
	doneA := make(chan probeResult, 1)
	go func() {
		help, err := codexQueueHelp(context.Background(), cli, homeA)
		doneA <- probeResult{help, err}
	}()

	deadline := time.After(3 * time.Second)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		select {
		case <-deadline:
			t.Fatal("the first probe never started")
		case <-ticker.C:
		}
	}

	// The blocked probe is still running; another home's cold probe must complete without waiting for it.
	start := time.Now()
	helpB, err := codexQueueHelp(context.Background(), cli, homeB)
	if err != nil {
		t.Fatalf("cold probe for the other home failed while A blocked: %v", err)
	}
	if !HasFlag(helpB, "--thread") {
		t.Fatalf("unexpected help for home B: %q", helpB)
	}
	if waited := time.Since(start); waited > 2*time.Second {
		t.Fatalf("other-home probe blocked for %v behind the running probe", waited)
	}

	// The cached hit must also be served without waiting for A.
	start = time.Now()
	if helpB2, err := codexQueueHelp(context.Background(), cli, homeB); err != nil || helpB2 != helpB {
		t.Fatalf("cached probe for home B failed: %q %v", helpB2, err)
	}
	if waited := time.Since(start); waited > 500*time.Millisecond {
		t.Fatalf("cached probe for home B took %v behind the running probe", waited)
	}

	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case res := <-doneA:
		if res.err != nil || !HasFlag(res.help, "--thread") {
			t.Fatalf("first probe failed after release: %q %v", res.help, res.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first probe did not finish after release")
	}
}

// A probe that finishes after one for another version of the program was kept leaves that later answer alone.
func TestQueueHelpDoesNotReplaceALaterVersionsProbe(t *testing.T) {
	dir := t.TempDir()
	home, started, release := filepath.Join(dir, "home"), filepath.Join(dir, "started"), filepath.Join(dir, "release")
	cli, kept := filepath.Join(dir, "codex"), filepath.Join(dir, "codex.old")
	useBundledCLIs(t, cli)
	write := func(path, script string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write(cli, fmt.Sprintf("echo started > '%s'\nwhile [ ! -f '%s' ]; do sleep 0.01; done\nprintf '%%s old\\n' '%s'\n", started, release, codexThreadQueueHelp))
	old := make(chan string, 1)
	go func() {
		help, _ := codexQueueHelp(context.Background(), cli, home)
		old <- help
	}()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) { // sleep-ok: polls for a child process
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the first probe never started")
		}
	}
	if err := os.Rename(cli, kept); err != nil {
		t.Fatal(err)
	}
	write(cli, fmt.Sprintf("printf '%%s new\\n' '%s'\n", codexThreadQueueHelp))
	later, err := codexQueueHelp(context.Background(), cli, home)
	if err != nil || !strings.Contains(later, "new") {
		t.Fatalf("the later version's probe: %q %v", later, err)
	}
	// The old file is back when its probe ends, so only the cache says that another version answered since.
	if err := os.Rename(kept, cli); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if help := <-old; !strings.Contains(help, "old") {
		t.Fatalf("the first probe answered %q", help)
	}
	queueBuild.Lock()
	defer queueBuild.Unlock()
	if got := queueBuild.byHome[cli+"\x00"+home]; got.help != later {
		t.Fatalf("the cache holds %q, want the later version's %q", got.help, later)
	}
}
