package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

// InShellInit: this process was launched through an interactive shell (zsh -ic / bash -ic) that has not finished
// sourcing its rc files yet (no assistantShellReady line and no assistant JSON output). Interactive shells ignore
// SIGTERM, so sending SIGTERM to the group kills the current rc-file child and lets the shell continue into launching
// claude after stop() was called; there is no claude process yet to shut down gracefully.
func (p *Process) InShellInit() bool {
	if p.start.Agent != "claude" || p.ready == nil || p.start.TUI || proto.IsExternalLauncher(p.start.Launcher) {
		return false
	}
	if p.HasStarted() {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.shellReadyAt.IsZero()
}

// Stop ends p, unless something ends it already.
func (p *Process) Stop() {
	if p.BeginStop(false) {
		p.SignalStop()
	}
}

// BeginStop is true for the one caller that is to end p (signalStop); restart: its node goes away with it.
func (p *Process) BeginStop(restart bool) bool {
	id, _ := ExitSnapshot(p)
	return BeginStop(&p.stopFlag, id, p.cmd, restart, p.runner)
}

func (p *Process) SignalStop() {
	signal := func(force bool) { _ = p.runner.Signal(force) }
	if p.runner == nil {
		if p.stdin != nil {
			_ = p.stdin.Close()
		}
		if p.cmd == nil || p.cmd.Process == nil || !p.Alive() {
			return
		}
		signal = func(force bool) { _ = osproc.StopGroup(p.cmd.Process.Pid, force) }
	}
	SignalStop(p.InShellInit(), p.runner != nil, p.exitCh, signal)
}

func (p *Process) WaitExitDone() {
	if p == nil {
		return
	}
	if p.exitDone != nil {
		<-p.exitDone
		return
	}
	if p.exitCh != nil {
		<-p.exitCh
	}
}

// Reapable: idle long enough to end, or no longer running. Background tasks and monitors are children of the process
// (killed with it) and wake it when they report, so a process waiting on them stays (2026-10-30: a 23-minute
// background command was killed at minute 20 and the conversation never heard back).
func (p *Process) Reapable(now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return reapable(p, now, false)
}

// IdleCompactable: about to be let go with a context worth compacting first. Threshold/role rules live
// in compactbeforeinput and are unit-tested there; the release token threshold replaces the window default.
func (p *Process) IdleCompactable() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return idleCompactable(p)
}
