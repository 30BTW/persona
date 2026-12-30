package assistant

import (
	"os"
	"testing"
	"time"
)

func restartReceipts(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if e.Type().IsRegular() && hasPrefix(e.Name(), restartPrefix) {
			names = append(names, e.Name())
		}
	}
	return names
}

func hasPrefix(s, prefix string) bool {
	return len(s) >= len(prefix) && s[:len(prefix)] == prefix
}

func TestRestartSpoolReplayLifecycle(t *testing.T) {
	started := time.Now().Add(-time.Minute)
	at := time.Now().UnixNano()
	dir := t.TempDir()
	if err := QueueRestart(dir, "session", started, 5, at); err != nil {
		t.Fatal(err)
	}
	names := restartReceipts(t, dir)
	if len(names) != 1 {
		t.Fatalf("want one receipt, got %v", names)
	}

	// A matching write is applied and the receipt is retained pending load confirmation.
	ReplayRestarts(dir, func(id string, startedMicros, previous, rev int64) bool {
		if id != "session" || startedMicros != started.UnixMicro() || previous != 5 || rev != at {
			t.Fatalf("unexpected receipt fields: %q %d %d %d", id, startedMicros, previous, rev)
		}
		return true
	}, t.Errorf)
	if names = restartReceipts(t, dir); len(names) != 1 {
		t.Fatalf("applied receipt removed before confirmation: %v", names)
	}

	// The next replay no longer applies (confirmed/superseded/missing); the receipt is removed.
	ReplayRestarts(dir, func(string, int64, int64, int64) bool { return false }, t.Errorf)
	if names = restartReceipts(t, dir); len(names) != 0 {
		t.Fatalf("confirmed receipt still present: %v", names)
	}
}
