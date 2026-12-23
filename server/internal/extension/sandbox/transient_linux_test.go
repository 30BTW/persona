package sandbox

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakePrograms puts shell scripts of these names first on PATH and forgets what was probed before and after.
func fakePrograms(t *testing.T, scripts map[string]string) {
	t.Helper()
	dir := t.TempDir()
	for name, body := range scripts {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	resetProbe()
	t.Cleanup(resetProbe)
}

// A bwrap killed before it answered says nothing about the machine; one that answered no, or is missing, does.
func TestProbeTellsCutShortFromRefused(t *testing.T) {
	second := filepath.Join(t.TempDir(), "second")
	for _, c := range []struct {
		name, bwrap, why string
		transient        bool
	}{
		{"killed", "kill -9 $$", "signal: killed", true},
		{"killed at the mounts", "test -e " + second + " && kill -9 $$; : > " + second, "signal: killed", true},
		{"terminated", "kill -TERM $$", "signal: terminated", true},
		{"stopped by seccomp", "ulimit -c 0; kill -SYS $$", "signal: bad system call", false},
		{"crashed", "ulimit -c 0; kill -SEGV $$", "signal: segmentation fault", false},
		{"aborted", "ulimit -c 0; kill -ABRT $$", "signal: aborted", false},
		{"illegal instruction", "ulimit -c 0; kill -ILL $$", "signal: illegal instruction", false},
		{"bus error", "ulimit -c 0; kill -BUS $$", "signal: bus error", false},
		{"arithmetic error", "ulimit -c 0; kill -FPE $$", "signal: floating point exception", false},
		{"namespaces refused", "echo 'No permissions to create new namespace' >&2; exit 1", "No permissions", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			fakePrograms(t, map[string]string{"bwrap": c.bwrap})
			if sup := Probe(); sup.Available() || sup.Transient != c.transient || !strings.Contains(sup.Why, c.why) {
				t.Fatalf("%+v, want transient %v and %q", sup, c.transient, c.why)
			}
		})
	}
	t.Run("missing", func(t *testing.T) {
		fakePrograms(t, nil)
		t.Setenv("PATH", t.TempDir())
		if sup := Probe(); sup.Available() || sup.Transient || sup.Reason == nil || sup.Reason.Key != "extension-status.sandbox_no_bwrap" {
			t.Fatalf("%+v", sup)
		}
	})
}

func TestCutShortByDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := exec.CommandContext(ctx, "sleep", "60").Run(); err == nil || !cutShort(ctx, err) {
		t.Fatalf("a probe past its deadline: %v", err)
	}
	if err := exec.CommandContext(t.Context(), "false").Run(); err == nil || cutShort(t.Context(), err) {
		t.Fatalf("a probe that answered no: %v", err)
	}
}

// ageProbes makes what was probed for self old enough to be tried again.
func ageProbes(self string) {
	probeMu.Lock()
	defer probeMu.Unlock()
	probedAt = probedAt.Add(-probeRetryInterval)
	if v, ok := strictProbes.Load(self); ok {
		r := v.(*strictProbeResult)
		r.at = r.at.Add(-probeRetryInterval)
	}
}

// A systemd-run cut short says nothing about scopes: a success kept without one would run every extension without its
// memory and CPU limits until the manager restarts. One that answers no is kept, as before.
func TestProbeKeepsNoScopeOnlyWhenRefused(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state")
	fakePrograms(t, map[string]string{"bwrap": "exit 0", "systemd-run": "test -e " + state + " || kill -9 $$"})
	if sup := Probe(); sup.Available() || !sup.Transient || sup.Reason == nil || sup.Reason.Key != "extension-status.sandbox_scope" {
		t.Fatalf("systemd-run cut short: %+v", sup)
	}
	if err := os.WriteFile(state, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ageProbes("")
	if sup := Probe(); !sup.Available() || !sup.Scope || sup.Transient {
		t.Fatalf("systemd-run answers now: %+v", sup)
	}
	fakePrograms(t, map[string]string{"bwrap": "exit 0", "systemd-run": "exit 1"})
	if sup := Probe(); !sup.Available() || sup.Scope || sup.Transient {
		t.Fatalf("systemd-run refused: %+v", sup)
	}
}

// A slow bwrap leaves systemd-run its own time.
func TestProbeScopeHasItsOwnTime(t *testing.T) {
	old := probeTime
	t.Cleanup(func() { probeTime = old })
	probeTime = 4 * time.Second
	fakePrograms(t, map[string]string{"bwrap": "exec sleep 1.2", "systemd-run": "exec sleep 2.4"})
	if sup := Probe(); !sup.Available() || !sup.Scope {
		t.Fatalf("each step within its time: %+v", sup)
	}
}

// Callers of a strict probe that was cut short share its answer for probeRetryInterval instead of each running it.
func TestStrictProbeCutShortIsShared(t *testing.T) {
	self, runs := filepath.Join(t.TempDir(), "personad"), filepath.Join(t.TempDir(), "runs")
	fakePrograms(t, map[string]string{"bwrap": "exit 0", "systemd-run": `case "$*" in *--unit*) echo >> ` + runs + `; kill -9 $$;; esac`})
	probe := func(want int) {
		t.Helper()
		var wg sync.WaitGroup
		for range 5 {
			wg.Go(func() {
				if err := ProbeStrict(self); !IsTransient(err) {
					t.Errorf("cut short: %v", err)
				}
			})
		}
		wg.Wait()
		if raw, err := os.ReadFile(runs); err != nil || len(raw) != want {
			t.Fatalf("%d runs, want %d (%v)", len(raw), want, err)
		}
	}
	probe(1)
	ageProbes(self)
	probe(2)
}

// The strict probe is kept for the process's life, so one that was cut short must not be.
func TestStrictProbeTriesAgainAfterCutShort(t *testing.T) {
	self := filepath.Join(t.TempDir(), "personad")
	fakePrograms(t, map[string]string{"bwrap": "kill -9 $$"})
	if err := ProbeStrict(self); err == nil || !strings.Contains(err.Error(), "signal: killed") {
		t.Fatalf("cut short: %v", err)
	}
	ageProbes(self)
	fakePrograms(t, map[string]string{"bwrap": "exit 0", "systemd-run": `case "$*" in *--unit*) kill -9 $$;; esac`})
	if err := ProbeStrict(self); err == nil || !strings.Contains(err.Error(), "resource enforcement") {
		t.Fatalf("the resource check cut short: %v", err)
	}
	ageProbes(self)
	fakePrograms(t, map[string]string{"bwrap": "exit 0", "systemd-run": "exit 0"})
	if err := ProbeStrict(self); err != nil {
		t.Fatalf("the machine answers now: %v", err)
	}
	fakePrograms(t, map[string]string{"bwrap": "exit 1"})
	if err := ProbeStrict(self); err != nil {
		t.Fatalf("a settled answer is kept: %v", err)
	}
}
