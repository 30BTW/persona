package codexapptest

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// CheckRegistration pauses an old rollout comparison at its first filesystem
// lookup. Both starts and other writers must still be able to use the registry.
func CheckRegistration(t *testing.T, home string,
	register func(string, string, string, bool, func(string) (os.FileInfo, error)) string,
	start func(string, string, string) string,
	lookup func(string) (string, bool),
	block func([]string),
) {
	t.Helper()
	const history = "50923456-1000-4000-8000-000000000001"
	const fresh = "50923456-1000-4000-8000-000000000002"
	dir := t.TempDir()
	old, candidate, winner := filepath.Join(dir, "old.jsonl"), filepath.Join(dir, "candidate.jsonl"), filepath.Join(dir, "winner.jsonl")
	middle, latest := filepath.Join(dir, "middle.jsonl"), filepath.Join(dir, "latest.jsonl")
	for i, p := range []string{old, candidate, winner, middle, latest} {
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		at := time.Unix(1700000000+int64(i)*60, 0)
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
	id := register(dir, history, old, false, os.Stat)
	if id == "" {
		t.Fatal("initial registration failed")
	}
	// Use a channel for the actual ordering. The timeout only reports a
	// regression if the registry mutex is still held during Stat.
	duringLookup := func(next string, other func()) string {
		t.Helper()
		paused, release, done := make(chan struct{}), make(chan struct{}), make(chan string, 1)
		go func() {
			first := true
			done <- register(dir, history, next, false, func(p string) (os.FileInfo, error) {
				if first {
					first = false
					close(paused)
					<-release
				}
				return os.Stat(p)
			})
		}()
		select {
		case <-paused:
		case <-done:
			t.Fatal("conflicting paths were not checked")
		}
		ready := make(chan struct{})
		go func() { defer close(ready); other() }()
		select {
		case <-ready:
		case <-time.After(5 * time.Second):
			close(release)
			<-done
			<-ready
			t.Fatal("registry stayed locked across a rollout lookup")
		}
		close(release)
		return <-done
	}
	got := duringLookup(candidate, func() {
		newID := start(home, fresh, "")
		if _, ok := lookup(newID); newID == "" || !ok {
			t.Error("unrelated assistant thread was not registered")
		}
		if register(dir, history, winner, false, os.Stat) != id {
			t.Error("concurrent update failed")
		}
	})
	if path, ok := lookup(id); got != id || !ok || path != winner {
		t.Fatalf("slow comparison replaced the newer path: %q, %q", got, path)
	}
	// The opposite ordering must commit the candidate, not just drop the slow writer.
	got = duringLookup(latest, func() {
		if register(dir, history, middle, false, os.Stat) != id {
			t.Error("concurrent update failed")
		}
	})
	if path, ok := lookup(id); got != id || !ok || path != latest {
		t.Fatalf("lost the newer candidate: %q, %q", got, path)
	}
	if got := duringLookup(old, func() { block([]string{dir}) }); got != "" {
		t.Fatalf("blocked home registered as %q", got)
	}
	if _, ok := lookup(id); ok {
		t.Fatal("slow comparison restored a pruned thread")
	}
	// Minimized from the generated schedule. Removing the rule again while
	// the read is paused must not let the old registration recreate the key.
	block(nil)
	if register(dir, history, old, false, os.Stat) != id {
		t.Fatal("failed to re-admit history")
	}
	got = duringLookup(candidate, func() {
		block([]string{dir})
		block(nil)
	})
	if _, ok := lookup(id); got != "" || ok {
		t.Fatal("unblocking the home resurrected a pruned registration")
	}
}

// SeedDirectoryScan creates the two history entries and the database that a
// blocked directory must never read, alongside the empty default directory.
func SeedDirectoryScan(t *testing.T, defaultCodex, ephemeral, workCodex, ephemeralThread, workThread string) (string, string) {
	t.Helper()
	for _, dir := range []string{defaultCodex, ephemeral, workCodex} {
		if err := os.MkdirAll(filepath.Join(dir, "sessions", "2026", "12", "08"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Put a rollout and a queue_*.sqlite file inside the ephemeral home so any accidental scan or sqlite3 spawn is caught.
	ephemeralRollout := filepath.Join(ephemeral, "sessions", "2026", "12", "08", "rollout-2026-12-08T00-00-00-"+ephemeralThread+".jsonl")
	if err := os.WriteFile(ephemeralRollout, []byte(`{"type":"session_meta","payload":{"id":"`+ephemeralThread+`","cwd":"/tmp/work"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ephemeral, "queue_1.sqlite"), []byte("not-a-db"), 0o600); err != nil {
		t.Fatal(err)
	}
	workRollout := filepath.Join(workCodex, "sessions", "2026", "12", "08", "rollout-2026-12-08T00-00-00-"+workThread+".jsonl")
	if err := os.WriteFile(workRollout, []byte(`{"type":"session_meta","payload":{"id":"`+workThread+`","cwd":"/tmp/work"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return ephemeralRollout, workRollout
}
