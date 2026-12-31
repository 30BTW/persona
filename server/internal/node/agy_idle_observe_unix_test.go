//go:build !windows && (!node_shard || node_agy)

package node

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/compactbeforeinput"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// An older connection still reading the thresholds when another takes the session over must not write what it saw: the
// new owner's compaction would lose its token, and its result would be dropped.
func TestAgyObservationAfterATakeoverIsDropped(t *testing.T) {
	n, host1, _ := runtimeCompactFixture(t)
	now := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	setAgyIdleClock(n, now)
	id, cwd := runtimeCompactTestID, filepath.Join(n.home, "proj")
	recordtest.Put(n.state, id, recordtest.Row{Launcher: agyAgent, Cwd: cwd})
	row := proto.Session{SessionID: id, Cwd: cwd, Status: proto.StatusDone, Rev: 2, ContextTokens: 250_000, UpdatedAt: now}
	pushAgyRow(t, n, host1, row)
	row.Rev = 3 // answered only after the list before it was observed
	pushAgyRow(t, n, host1, row)
	h1 := n.runtimes.ownerOf(id)
	hello := assistantRuntimeHello()
	hello["runtime"], hello["name"], hello["launcher"], hello["agent"] = "agy-alt", "Antigravity Alt", "agy-alt", agyAgent
	other := proto.Session{SessionID: "agy-22222222-aaaa-bbbb-cccc-222222222222", Cwd: cwd, Status: proto.StatusDone, Rev: 1}
	host2 := dialRuntime(t, n, hello)
	pushAgyRow(t, n, host2, other)
	other.Rev = 2 // as above
	pushAgyRow(t, n, host2, other)
	h2 := n.runtimes.ownerOf(other.SessionID)

	// The thresholds are read again from a file that answers when the test says so.
	policy := filepath.Join(n.dir, "agy-idle-compaction.json")
	_ = os.Remove(policy)
	if err := os.MkdirAll(n.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(policy, 0o600); err != nil {
		t.Fatal(err)
	}
	n.agyIdlePolicy = compactbeforeinput.AgyIdlePolicy{}
	observed := make(chan struct{})
	go func() {
		defer close(observed)
		seen := row
		seen.ContextTokens = 0 // below every threshold: it would clear the latch and the token
		n.observeAgySessions(h1, []proto.Session{seen})
	}()
	answer, err := os.OpenFile(policy, os.O_WRONLY, 0) // opens once the observation reads it
	if err != nil {
		t.Fatal(err)
	}
	defer answer.Close()

	n.runtimes.setSessions(h1, nil)
	row.Rev = 4
	n.runtimes.setSessions(h2, []proto.Session{row})
	if owner := n.runtimes.ownerOf(id); owner != h2 {
		t.Fatal("the new connection does not own the session")
	}
	attempt := n.agyIdle.Begin(h2, id, agy.IdleMatch{}, false, now)
	if _, err := answer.WriteString("{}"); err != nil {
		t.Fatal(err)
	}
	answer.Close()
	<-observed
	if st, ok := n.agyIdle.Snapshot(id); !ok || st.Host() != h2 || st.AttemptToken() != attempt.Token() || !st.Attempted() {
		t.Fatalf("the late observation left %+v, want the new owner's attempt", st)
	}
	n.agyIdle.Settle(id, attempt, false, now, nil, now)
	if st, _ := n.agyIdle.Snapshot(id); st.AttemptToken() != 0 || st.CompactedRowAt().IsZero() {
		t.Fatalf("the new owner's result was dropped: %+v", st)
	}
}
