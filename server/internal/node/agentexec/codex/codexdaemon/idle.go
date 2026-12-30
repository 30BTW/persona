package codexdaemon

import (
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhooks"
	"github.com/nwverse/persona/server/internal/proto"
)

// SeenState is one loaded thread's read/cut freshness from an app-server refresh.
type SeenState struct {
	ephemeral bool
	known     bool
	cut       time.Time
	read      time.Time
}

// NewSeenState builds a seen-thread snapshot.
func NewSeenState(ephemeral, known bool, cut, read time.Time) SeenState {
	return SeenState{ephemeral: ephemeral, known: known, cut: cut, read: read}
}

// ThreadState is one app-server thread's activity-relevant fields.
type ThreadState struct {
	status          string
	turn            string
	startingPersona bool
}

// NewThreadState builds a thread snapshot.
func NewThreadState(status, turn string, startingPersona bool) ThreadState {
	return ThreadState{status: status, turn: turn, startingPersona: startingPersona}
}

// RemoteState is one connected app-server's idle/active facts, captured under
// the connection lock by the node.
type RemoteState struct {
	ready   bool
	hasWire bool
	slow    int
	asks    int
	seen    []SeenState
	threads []ThreadState
}

// NewRemoteState builds a remote snapshot.
func NewRemoteState(ready, hasWire bool, slow, asks int, seen []SeenState, threads []ThreadState) RemoteState {
	return RemoteState{ready: ready, hasWire: hasWire, slow: slow, asks: asks, seen: seen, threads: threads}
}

// Classify reports whether the remote has an active turn and whether every
// loaded thread is provably idle. The node uses active to refuse a restart and
// idle (with !active) to mark the home verified idle.
func (r RemoteState) Classify() (active, idle bool) {
	active = r.asks != 0
	idle = r.ready && r.hasWire && r.slow == 0
	for _, seen := range r.seen {
		idle = idle && (seen.ephemeral || seen.known && !seen.cut.After(seen.read))
	}
	for _, t := range r.threads {
		idle = idle && (t.status == proto.StatusIdle || t.status == proto.StatusDone)
		if t.turn != "" || t.status == proto.StatusWorking || t.status == proto.StatusBlocked || t.startingPersona {
			active = true
			break
		}
	}
	return active, idle
}

// HookState is one Codex hook report's activity-relevant fields.
type HookState struct {
	status    string
	event     string
	subagent  bool
	at        time.Time
	parentPID int
}

// NewHookState builds a hook snapshot.
func NewHookState(status, event string, subagent bool, at time.Time, parentPID int) HookState {
	return HookState{status: status, event: event, subagent: subagent, at: at, parentPID: parentPID}
}

// HookActive reports whether a hook-backed turn is still active. Long-running
// tools can be quiet for minutes; elapsed time alone never proves their turn
// ended, so a non-stop hook stays active while its parent process is alive.
func (h HookState) Active(now time.Time, freshFor time.Duration, alive func(int) bool) bool {
	active := h.status == proto.StatusWorking || h.status == proto.StatusBlocked || h.subagent &&
		(h.event == codexhooks.EventSubagentStart || h.event == codexhooks.EventPrompt ||
			h.event == codexhooks.EventPreTool || h.event == codexhooks.EventPostTool)
	elapsed := now.Sub(h.at)
	fresh := elapsed >= 0 && elapsed < freshFor
	return active && (fresh || h.event != codexhooks.EventStop && (h.parentPID == 0 || alive == nil || alive(h.parentPID)))
}
