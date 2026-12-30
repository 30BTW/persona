//go:build !windows && (!node_shard || node_assistant)

package node

import (
	"syscall"
	"testing"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
)

// exitSignal is the signal that ended p, or 0 if it exited on its own; p has exited.
func exitSignal(t *testing.T, p *nodeassistant.Process) syscall.Signal {
	t.Helper()
	ws, ok := nowOf(p).Cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok {
		t.Fatalf("%s: no wait status", p.ID())
	}
	if !ws.Signaled() {
		return 0
	}
	return ws.Signal()
}

// A kept conversation that ignores SIGTERM is killed before the end returns: the resident node exits or execs right
// after it, and the delayed SIGKILL stop() leaves to a goroutine would die with the node, leaving the conversation
// running orphaned. One that ends on SIGTERM next to it is not killed.
func TestStopAllKillsAConversationThatIgnoresTerm(t *testing.T) {
	shortenKeeperStop(t, 200*time.Millisecond, 10*time.Second)
	k := newResidentShare()
	stubborn := keptShell(t, k, "11111111-2222-3333-4444-000000000021", `trap '' TERM; echo ready; exec sleep 60`)
	polite := keptShell(t, k, "11111111-2222-3333-4444-000000000022", `echo ready; exec cat`)

	k.end()
	w63Check(t, !stubborn.Alive() && !polite.Alive(), "the end returned before exit")
	if sig := exitSignal(t, stubborn); sig != syscall.SIGKILL {
		t.Fatalf("the conversation ignoring SIGTERM ended by %v, want SIGKILL", sig)
	}
	w63Check(t, exitSignal(t, polite) != syscall.SIGKILL, "a conversation that ends on SIGTERM was killed")
}

// Conversations that end when asked are waited for, not killed: the end returns once they have exited, without
// waiting out its grace.
func TestStopAllReturnsOnceConversationsEnd(t *testing.T) {
	shortenKeeperStop(t, time.Minute, 10*time.Second)
	k := newResidentShare()
	ps := []*nodeassistant.Process{
		keptShell(t, k, "11111111-2222-3333-4444-000000000023", `echo ready; exec cat`),
		keptShell(t, k, "11111111-2222-3333-4444-000000000024", `echo ready; exec cat`),
	}

	start := time.Now()
	k.end()
	if d := time.Since(start); d >= keeperStopGrace {
		t.Fatalf("the end took %s: it waited out its grace", d)
	}
	for _, p := range ps {
		w63Check(t, !p.Alive(), "the end returned before exit")
		if sig := exitSignal(t, p); sig == syscall.SIGKILL {
			t.Fatalf("%s was killed although it ended when asked", p.ID())
		}
	}
	w63Check(t, k.holder(ps[0].ID()) == nil && k.holder(ps[1].ID()) == nil, "the end left conversations kept")
}
