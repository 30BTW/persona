package claude

import (
	"os"
	"testing"
	"time"
)

func bgProcForOpenElsewhere(pid int, id, entrypoint string) BgProc {
	return NewBgProc(pid, id, entrypoint, "/w", "", "", "interactive", "idle", 0, "", "", false, 0, "", "", 0, "", "")
}

// A record of the node's own process does not block its own warm-start retry
// when its tracked leader is excluded; without that exclusion the same live
// record still guards a second writer.
func TestOpenElsewhereSkipsOwnedProcessTree(t *testing.T) {
	const id = "0bd545f1-681d-4d98-bf5a-eb7c1251a0f0"
	pid := os.Getpid()
	procs := []BgProc{bgProcForOpenElsewhere(pid, id, "cli")}

	if got, where, ok := OpenElsewhere(procs, id, pid); ok {
		t.Fatalf("owned process reported as open elsewhere: %d %s", got, where)
	}
	got, where, ok := OpenElsewhere(procs, id)
	if !ok || got != pid || where != WhereTerminal {
		t.Fatalf("unfiltered guard = (%d, %q, %v), want (%d, %q, true)", got, where, ok, pid, WhereTerminal)
	}
	if _, _, ok := OpenElsewhere(procs, "2b000000-0000-4000-8000-0000000000b2"); ok {
		t.Fatal("another session's process blocked this id")
	}
}

// The grace clock belongs to the process incarnation: a reused pid starts a
// new grace period, and entries not seen for forget are dropped.
func TestPaneGraceBookRestartsOnProcessStart(t *testing.T) {
	var book PaneGraceBook
	base := time.Unix(1000, 0)
	const grace = 5 * time.Second
	const forget = time.Minute

	if !book.Observe(7, "start-a", base, grace, forget) {
		t.Fatal("first sight is inside grace")
	}
	if book.Observe(7, "start-a", base.Add(6*time.Second), grace, forget) {
		t.Fatal("grace did not expire")
	}
	if !book.Observe(7, "start-b", base.Add(6*time.Second), grace, forget) {
		t.Fatal("a new process at the same pid kept the old clock")
	}
	if !book.Observe(8, "other", base.Add(7*time.Second), grace, forget) {
		t.Fatal("second pid first sight is inside grace")
	}
	book.Observe(7, "start-b", base.Add(2*time.Minute), grace, forget)
	book.mu.Lock()
	defer book.mu.Unlock()
	if _, ok := book.seen[8]; ok {
		t.Fatal("stale pane grace entry was not forgotten")
	}
}
