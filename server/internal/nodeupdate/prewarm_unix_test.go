//go:build unix

package nodeupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func withBackupPrewarmTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	old := backupPrewarmTimeout
	backupPrewarmTimeout = d
	t.Cleanup(func() { backupPrewarmTimeout = old })
}

func withWatchdogReadyTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	old := watchdogReadyTimeout
	watchdogReadyTimeout = d
	t.Cleanup(func() { watchdogReadyTimeout = old })
}

func waitPIDExited(t *testing.T, pid int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("child pid %d still alive after %s (kill 0: %v)", pid, timeout, err)
		}
		<-ticker.C
	}
}

func TestPrewarmBackupBinaryWarmsAndTimesOutCleanly(t *testing.T) {
	t.Run("warms-slow-first-run", func(t *testing.T) {
		withBackupPrewarmTimeout(t, 5*time.Second)
		path := scannedCheckFixture(t, t.TempDir(), "0.3")
		if err := prewarmBackupBinary(t.Context(), path); err != nil {
			t.Fatalf("prewarmBackupBinary: %v", err)
		}
		if _, err := os.Stat(path + ".scanned"); err != nil {
			t.Fatalf("expected backup pre-warm to execute node-update-check once: %v", err)
		}
	})

	t.Run("times-out-and-kills-child", func(t *testing.T) {
		withBackupPrewarmTimeout(t, 200*time.Millisecond)
		dir := t.TempDir()
		pidFile := filepath.Join(dir, "child.pid")
		backup := filepath.Join(dir, "slow-backup")
		script := "#!/bin/sh\nprintf '%s' \"$$\" >\"" + pidFile + "\"\nexec sleep 30\n"
		if err := os.WriteFile(backup, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		err := prewarmBackupBinary(t.Context(), backup)
		if err == nil || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "node-update-check timed out after 200ms") {
			t.Fatalf("prewarmBackupBinary error = %v, want timeout diagnostic", err)
		}
		if elapsed := time.Since(start); elapsed > 3*time.Second {
			t.Fatalf("prewarmBackupBinary took %s, expected fast timeout", elapsed)
		}
		if raw, readErr := os.ReadFile(pidFile); readErr == nil {
			if pid, parseErr := strconv.Atoi(strings.TrimSpace(string(raw))); parseErr == nil && pid > 1 {
				waitPIDExited(t, pid, 3*time.Second)
			}
		}
	})
}

func writeWatchdogTestMarker(t *testing.T, dir, backup, id string) string {
	t.Helper()
	exe := filepath.Join(dir, "resident")
	stage := filepath.Join(dir, ".node-update-stage-"+id)
	p := pending{
		ID:           id,
		Exe:          exe,
		Backup:       backup,
		Stage:        stage,
		Version:      "next",
		From:         "old",
		OldHash:      strings.Repeat("a", 64),
		NewHash:      strings.Repeat("b", 64),
		PID:          os.Getpid(),
		ProcessStart: "resident-start",
		Deadline:     time.Now().Add(time.Hour),
	}
	if err := savePending(p); err != nil {
		t.Fatal(err)
	}
	return markerPath(exe)
}

func TestStartDetachedWatchdogReadinessTimeout(t *testing.T) {
	const txID = "0123456789abcdef0123456789abcdef"

	t.Run("slow-ready-succeeds-within-timeout", func(t *testing.T) {
		withWatchdogReadyTimeout(t, 2*time.Second)
		dir, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		backup := backupPath(filepath.Join(dir, "resident"), txID)
		marker := writeWatchdogTestMarker(t, dir, backup, txID)
		// Wait 0.3s before sending the fd 3 readiness byte, then stay alive until killed or cleaned up.
		script := "#!/bin/sh\nsleep 0.3\nprintf '\\001' >&3\nexec sleep 30\n"
		if err := os.WriteFile(backup, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}

		if err := startDetachedWatchdog(backup, marker, txID); err != nil {
			t.Fatalf("startDetachedWatchdog: %v", err)
		}
		p, err := loadPending(marker)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if p.WatchPID > 1 {
				_ = syscall.Kill(p.WatchPID, syscall.SIGKILL)
				waitPIDExited(t, p.WatchPID, 3*time.Second)
			}
		})
		if p.WatchPID < 2 || p.WatchStart == "" {
			t.Fatalf("watchdog identity not recorded in marker: %+v", p)
		}
	})

	t.Run("timeout-kills-child-and-returns-deadline-error", func(t *testing.T) {
		withWatchdogReadyTimeout(t, 200*time.Millisecond)
		dir, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		pidFile := filepath.Join(dir, "watch.pid")
		backup := backupPath(filepath.Join(dir, "resident"), txID)
		marker := writeWatchdogTestMarker(t, dir, backup, txID)
		script := "#!/bin/sh\nprintf '%s' \"$$\" >\"" + pidFile + "\"\nexec sleep 30\n"
		if err := os.WriteFile(backup, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}

		start := time.Now()
		err = startDetachedWatchdog(backup, marker, txID)
		if err == nil || !errors.Is(err, os.ErrDeadlineExceeded) || !strings.Contains(err.Error(), "watchdog did not become ready") {
			t.Fatalf("startDetachedWatchdog error = %v, want readiness deadline error", err)
		}
		if elapsed := time.Since(start); elapsed > 3*time.Second {
			t.Fatalf("startDetachedWatchdog took %s, expected fast timeout", elapsed)
		}
		if raw, readErr := os.ReadFile(pidFile); readErr == nil {
			if pid, parseErr := strconv.Atoi(strings.TrimSpace(string(raw))); parseErr == nil && pid > 1 {
				waitPIDExited(t, pid, 3*time.Second)
			}
		}
	})

	t.Run("unexpected-ready-byte-kills-child", func(t *testing.T) {
		withWatchdogReadyTimeout(t, 2*time.Second)
		dir, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		pidFile := filepath.Join(dir, "watch.pid")
		backup := backupPath(filepath.Join(dir, "resident"), txID)
		marker := writeWatchdogTestMarker(t, dir, backup, txID)
		script := "#!/bin/sh\nprintf '%s' \"$$\" >\"" + pidFile + "\"\nprintf '\\002' >&3\nexec sleep 30\n"
		if err := os.WriteFile(backup, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}

		err = startDetachedWatchdog(backup, marker, txID)
		if err == nil || !strings.Contains(err.Error(), "watchdog did not become ready") || !strings.Contains(err.Error(), "unexpected readiness byte 2") {
			t.Fatalf("startDetachedWatchdog error = %v, want unexpected readiness byte error", err)
		}
		if raw, readErr := os.ReadFile(pidFile); readErr == nil {
			if pid, parseErr := strconv.Atoi(strings.TrimSpace(string(raw))); parseErr == nil && pid > 1 {
				waitPIDExited(t, pid, 3*time.Second)
			}
		}
	})
}
