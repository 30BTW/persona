package assistant

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
)

// workingLocked: stopping the process now would lose something it runs or holds (p.mu held): a turn, a background
// task, a compaction (an idle one, or the user's, which sets no busy flag, assistant_compact.go), or a message Claude
// Code queued and has not started, or was written and Claude Code has said nothing of yet (its lifecycle lines may
// still wait in the pipe behind a turn's result, or Claude Code may not have read it). A turn's result clears busy
// before the queued message's turn starts (assistant_queue.go), and a new process would never get that message; once
// Claude Code says it started, the turn is busy (commandLifecycle), as is a turn Claude Code starts on its own from its
// init (readAssistant). A round goes in as before then (superviseRound), and so does a message that needs every tool
// (assistantSend).
func (p *Process) workingLocked() bool { return len(p.tasks) > 0 || p.workingBesidesLocked() }

// workingBesidesLocked is workingLocked but for background tasks.
func (p *Process) workingBesidesLocked() bool {
	return p.inTurnLocked() || p.cx != nil && p.cx.engaged()
}

// inTurnLocked: a turn or a compaction runs, or Claude Code holds a message.
func (p *Process) inTurnLocked() bool {
	return p.busy || p.compacting || p.manual || slices.ContainsFunc(p.written, p.holdsLocked)
}

// engaged: a turn runs on c, or Codex waits for an answer.
func (c *CodexConn) engaged() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.turnID != "" || len(c.asks) > 0
}

// onlyTerminalsLocked: all that keeps Codex process p working is its background terminals (p.mu held). They never wake
// the conversation, so a queued settings edit, which leaves them running, does not wait for them (#39558).
func (p *Process) onlyTerminalsLocked() bool {
	return p.start.Agent == "codex" && p.Alive() && len(p.tasks) > 0 && !p.workingBesidesLocked()
}

// WorkWord says, for a log line, what keeps p working (workingLocked): its turn, its background tasks, a compaction or
// a message Claude Code holds.
func (p *Process) WorkWord() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var parts []string
	if p.busy {
		parts = append(parts, "a turn")
	}
	if n := len(p.tasks); n > 0 {
		parts = append(parts, strconv.Itoa(n)+" background task(s)")
	}
	if p.compacting || p.manual {
		parts = append(parts, "a compaction")
	}
	if slices.ContainsFunc(p.written, p.holdsLocked) {
		parts = append(parts, "a held message")
	}
	if len(parts) == 0 {
		return "nothing now"
	}
	return strings.Join(parts, ", ")
}

// holdsLocked: Claude Code may hold message w, written to p (p.mu held): it said it queued it, or says what became of
// every message (lifecycle) and has said nothing of this one yet, for up to assistantInputKeep. One that never says
// anything (no command_lifecycle) holds none it did not queue.
func (p *Process) holdsLocked(w agentexec.ProcessInput) bool {
	return w.Queued || p.lifecycle && time.Since(w.At) <= InputKeep
}

// settledLocked: p is not working and printed nothing for settle (p.mu held). A round's process reports itself working
// until then (assistantSessionsIn), so the manager keeps supervision messages for it in its relay queue
// (assistant/conversations.go drainRelays) until it settled.
func (p *Process) settledLocked(settle time.Duration) bool {
	return !p.workingLocked() && p.Quiet() >= settle
}

// Printed restarts p's quiet interval when it prints a line or the node sends a turn.
func (p *Process) Printed() { p.lastOut.Store(int64(time.Since(p.start.Born))) }

// LineRead notes that the reader is done with a line and back at the pipe (readAssistant): the quiet counts from now.
func (p *Process) LineRead() {
	p.Printed()
	p.reading.Add(-1)
}

// Quiet is the time since the latest send or output (including time spent reading the line), or since birth if neither
// has happened. It is zero while the reader is on a line, as a line behind it (a turn's init) is not read yet. The
// offset from born uses the monotonic clock so a wall-clock change cannot make a process look settled or unsettled.
func (p *Process) Quiet() time.Duration {
	if p.reading.Load() > 0 {
		return 0
	}
	return time.Since(p.start.Born) - time.Duration(p.lastOut.Load())
}

// ArmSettle says whether the caller arms the one look at p that is to come.
func (p *Process) ArmSettle() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	armed := p.settleArmed
	p.settleArmed = true
	return !armed
}

// SettledNow is that look. again: p is looked at once more after wait; terminalsOnly: its turn is over all the same, only
// background terminals run; retire: it is let go.
func (p *Process) SettledNow(subagent bool, settle time.Duration) (again, terminalsOnly, retire, gone bool, wait time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.Alive() {
		p.settleArmed = false
		return false, false, false, true, 0
	}
	if p.settledLocked(settle) && !subagent {
		p.settleArmed = false
		return false, false, p.retire, false, 0
	}
	wait = settle // working: what ends it may print nothing
	if !p.workingLocked() && !subagent {
		wait -= p.Quiet()
	}
	return true, p.onlyTerminalsLocked() && p.Quiet() >= settle, false, false, wait
}

// RoundFit is what a supervision round asks of p: whether it works, whether it is no Claude Code, and its version.
func (p *Process) RoundFit() (working, other bool, version string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.workingLocked(), p.start.Agent != "claude", p.claudeVersion
}

// AwaitTurn has a message wait for p's turn to end, until awaitedTurn. False once an earlier message went into p: this
// one joins it behind that one.
func (p *Process) AwaitTurn() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.retire {
		return false
	}
	p.awaited = true
	return true
}

func (p *Process) AwaitedTurn() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.awaited, p.awaitStopped = false, false
}

// AwaitOver is why that wait is over by now, "" while it goes on: after bound, or after exit for a p that was stopped
// meanwhile (stopped, which gives it until then to exit).
func (p *Process) AwaitOver(current bool, bound time.Time, exit func() time.Time) (why string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var exitBy time.Time
	if p.awaitStopped {
		exitBy = exit()
	}
	switch {
	case !p.Alive():
		why = "exited"
	case p.awaitStopped && time.Now().Before(exitBy):
	case !current:
		why = "replaced"
	case !p.inTurnLocked():
		why = "turn_ended"
	case !time.Now().Before(bound):
		why = "bound"
	}
	if why != "" && p.awaitStopped {
		why = "stopped"
	}
	if why != "" {
		p.awaited, p.awaitStopped = false, false
	}
	return why
}

// StopForAwaiter ends p if a message waits for its turn, which goes in once p exited.
func (p *Process) StopForAwaiter() bool {
	p.mu.Lock()
	awaited := p.awaited
	if awaited {
		p.awaitStopped = true
		p.forgetTaskInventoryLocked()
	}
	p.mu.Unlock()
	if awaited {
		p.Stop() // takes p.mu itself
	}
	return awaited
}
