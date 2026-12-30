package nodeupdate

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDefaultBackupPrewarmAndWatchdogReadyTimeouts(t *testing.T) {
	if defaultBackupPrewarmTimeout != 30*time.Second {
		t.Fatalf("defaultBackupPrewarmTimeout = %s, want 30s", defaultBackupPrewarmTimeout)
	}
	if defaultWatchdogReadyTimeout != 30*time.Second {
		t.Fatalf("defaultWatchdogReadyTimeout = %s, want 30s", defaultWatchdogReadyTimeout)
	}
	oldWatchTimeout := watchdogReadyTimeout
	t.Cleanup(func() { watchdogReadyTimeout = oldWatchTimeout })
	watchdogReadyTimeout = 0
	if got := watchdogReadyLimit(); got != defaultWatchdogReadyTimeout {
		t.Fatalf("watchdogReadyLimit() with zero override = %s, want %s", got, defaultWatchdogReadyTimeout)
	}
	watchdogReadyTimeout = 250 * time.Millisecond
	if got := watchdogReadyLimit(); got != 250*time.Millisecond {
		t.Fatalf("watchdogReadyLimit() with override = %s, want 250ms", got)
	}
}

func TestCommitPrewarmsBackupBeforeStartingWatchdog(t *testing.T) {
	m, data, _ := testManager(t)
	oldHash := hash(t, m.exe)
	id := receive(t, m, data, spec(data, "next"))

	var events []string
	var prewarmedPath, watchedPath string
	m.prewarmWatch = func(ctx context.Context, backup string) error {
		events = append(events, "prewarm")
		prewarmedPath = backup
		if got := hash(t, backup); got != oldHash {
			t.Errorf("pre-warm saw backup sha256 %s, want %s", got, oldHash)
		}
		if _, err := os.Stat(markerPath(m.exe)); !os.IsNotExist(err) {
			t.Errorf("pending marker already existed during backup pre-warm: %v", err)
		}
		return prewarmBackupBinary(ctx, backup)
	}
	m.startWatch = func(backup, path, txID string) error {
		events = append(events, "startWatch")
		watchedPath = backup
		if path != markerPath(m.exe) || txID != id {
			t.Errorf("startWatch args = (%q, %q), want (%q, %q)", path, txID, markerPath(m.exe), id)
		}
		return nil
	}

	res, err := m.Commit(t.Context(), id, nil)
	if err != nil || !res.Accepted {
		t.Fatalf("Commit = (%+v, %v), want accepted", res, err)
	}
	if !slices.Equal(events, []string{"prewarm", "startWatch"}) {
		t.Fatalf("event order = %v, want [prewarm startWatch]", events)
	}
	wantBackup := backupPath(m.exe, id)
	if prewarmedPath != wantBackup || watchedPath != wantBackup {
		t.Fatalf("backup paths = (prewarm=%q, watch=%q), want %q", prewarmedPath, watchedPath, wantBackup)
	}
}

func TestCommitDriftedBackupSkipsDuplicatePrewarm(t *testing.T) {
	m, data, _ := testManager(t)
	installExternally(t, m, intermediateFixture(t))
	id := receive(t, m, data, spec(data, "next"))

	prewarmCalls := 0
	m.prewarmWatch = func(context.Context, string) error {
		prewarmCalls++
		return nil
	}
	if res, err := m.Commit(t.Context(), id, nil); err != nil || !res.Accepted {
		t.Fatalf("Commit(drifted) = (%+v, %v), want accepted", res, err)
	}
	if prewarmCalls != 0 {
		t.Fatalf("drifted commit ran prewarmWatch %d times after rollbackVersion already checked backup", prewarmCalls)
	}
}

func TestCommitLogsAndContinuesWhenBackupPrewarmFails(t *testing.T) {
	t.Run("watchdog-succeeds", func(t *testing.T) {
		m, data, _ := testManager(t)
		logs := &signLog{}
		m.logf = logs.logf
		prewarmErr := errors.New("simulated pre-warm timeout")
		var events []string
		m.prewarmWatch = func(context.Context, string) error {
			events = append(events, "prewarm")
			return prewarmErr
		}
		m.startWatch = func(string, string, string) error {
			events = append(events, "startWatch")
			return nil
		}

		id := receive(t, m, data, spec(data, "next"))
		res, err := m.Commit(t.Context(), id, nil)
		if err != nil || !res.Accepted {
			t.Fatalf("Commit = (%+v, %v), want accepted when watchdog succeeds", res, err)
		}
		if !slices.Equal(events, []string{"prewarm", "startWatch"}) {
			t.Fatalf("event order = %v, want [prewarm startWatch]", events)
		}
		if !logs.has("backup pre-warm failed") || !logs.has(prewarmErr.Error()) {
			t.Fatalf("expected pre-warm failure log, got %v", logs.lines)
		}
	})

	t.Run("watchdog-also-fails-preserves-error-and-cleans-backup", func(t *testing.T) {
		m, data, _ := testManager(t)
		logs := &signLog{}
		m.logf = logs.logf
		before := hash(t, m.exe)
		watchErr := errors.New("watchdog did not become ready")
		m.prewarmWatch = func(context.Context, string) error {
			return errors.New("pre-warm failed")
		}
		m.startWatch = func(string, string, string) error {
			return watchErr
		}

		id := receive(t, m, data, spec(data, "next"))
		if _, err := m.Commit(t.Context(), id, nil); !errors.Is(err, watchErr) || !strings.Contains(err.Error(), "start node rollback watchdog") {
			t.Fatalf("Commit error = %v, want wrapped %v", err, watchErr)
		}
		if hash(t, m.exe) != before {
			t.Fatal("failed commit replaced installed executable")
		}
		for _, path := range []string{markerPath(m.exe), backupPath(m.exe, id)} {
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("failed commit left %s behind: %v", path, err)
			}
		}
		if !logs.has("backup pre-warm failed") {
			t.Fatalf("expected pre-warm failure log, got %v", logs.lines)
		}
	})
}

func TestCommitPrewarmRespectsContextCancellation(t *testing.T) {
	for _, returnErr := range []bool{true, false} {
		name := "returns-error"
		if !returnErr {
			name = "returns-nil-after-cancel"
		}
		t.Run(name, func(t *testing.T) {
			m, data, _ := testManager(t)
			before := hash(t, m.exe)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			watchCalled := false
			m.prewarmWatch = func(ctx context.Context, _ string) error {
				cancel()
				if returnErr {
					return ctx.Err()
				}
				return nil
			}
			m.startWatch = func(string, string, string) error {
				watchCalled = true
				return nil
			}

			id := receive(t, m, data, spec(data, "next"))
			if _, err := m.Commit(ctx, id, nil); !errors.Is(err, context.Canceled) {
				t.Fatalf("Commit error = %v, want context.Canceled", err)
			}
			if watchCalled {
				t.Fatal("canceled commit still started rollback watchdog")
			}
			if hash(t, m.exe) != before {
				t.Fatal("canceled commit replaced installed executable")
			}
			for _, path := range []string{markerPath(m.exe), backupPath(m.exe, id)} {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("canceled commit left %s behind: %v", path, err)
				}
			}
		})
	}
}
