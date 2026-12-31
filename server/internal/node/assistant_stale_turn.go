package node

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// A turn whose end the node never saw (#14351). A conversation's row says working while its process works
// (assistantSessionsIn: busy, or a round's process that has not settled), and everything that waits for the
// conversation reads that row: the manager holds the messages other conversations send it until the row stops saying
// working (assistant/conversations.go drainRelays), and a deployment waits for the main conversation to be idle. The
// stream's lines are what clear it (AssistantLine: the turn's result; commandLifecycle), and a line that never comes or
// comes in an order the node does not expect leaves working behind for good: the main conversation once said working
// for hours with no turn running, and its next turn's result was what ended it.
//
// So the row is checked against what runs, where it is computed, rather than by everyone who reads it. A Claude Code
// process that has said it works and then printed nothing for DefaultStaleTurnQuiet is looked at, at most every
// DefaultStaleTurnRecheck: when Claude Code's own record of the process (sessions/<pid>.json, which it rewrites as each
// turn starts and ends) has said idle for as long, and the transcript's last message ends a turn (an assistant line
// that stopped for anything but a tool call), the turn is over: busy is cleared, and so are the messages it still
// seemed to hold, as an idle Claude Code takes every message it queued at once. Both have to say so: a tool that runs
// for an hour prints nothing either, but its transcript ends on the tool call. Nothing is changed while it has
// background tasks, a compaction, or a model recovery in flight: those keep their own ends.

// claudeSessionFileTurn reads p's sessions/<pid>.json in the config directories Claude Code writes to (claudebg.go),
// the one of this process only (sameProcess: a pid can be reused).
func (n *Node) claudeSessionFileTurn(p *nodeassistant.Process) (string, time.Time, bool) {
	return nodeassistant.ClaudeSessionFileTurn(w12ClaudeFileDeps{n: n, p: p})
}

// reconcileStaleTurn ends p's turn when the node missed its end (see above): true when it did.
func (n *Node) reconcileStaleTurn(p *nodeassistant.Process) bool {
	return n.reconcileStaleTurnWith(p, nodeassistant.DefaultStaleTurnTiming(), (*Node).claudeSessionFileTurn)
}

func (n *Node) reconcileStaleTurnWith(p *nodeassistant.Process, timing nodeassistant.StaleTurnTiming, claudeTurn func(*Node, *nodeassistant.Process) (string, time.Time, bool)) bool {
	if p == nil || !p.Alive() {
		return false
	}
	cli, ok := n.cli(p.StartedWith().Agent).(quietTurns)
	return ok && cli.reconcileQuiet(p, timing, claudeTurn)
}

// quietTurns is a CLI that can say of a process that printed nothing for long whether its turn is over.
type quietTurns interface {
	reconcileQuiet(p *nodeassistant.Process, timing nodeassistant.StaleTurnTiming, claudeTurn func(*Node, *nodeassistant.Process) (string, time.Time, bool)) bool
}

// Codex is asked, and says so later.
func (c codexCLI) reconcileQuiet(p *nodeassistant.Process, timing nodeassistant.StaleTurnTiming, _ func(*Node, *nodeassistant.Process) (string, time.Time, bool)) bool {
	if p.Codex() != nil {
		c.n.maybeProbeStaleCodexTurn(p, timing)
	}
	return false
}

func (c claudeCLI) reconcileQuiet(p *nodeassistant.Process, timing nodeassistant.StaleTurnTiming, claudeTurn func(*Node, *nodeassistant.Process) (string, time.Time, bool)) bool {
	n := c.n
	n.mu.Lock()
	recovering := n.recoveries().Of(p.ID()) != nil
	n.mu.Unlock()
	now := time.Now()
	reason, quiet, out := p.LookStale(recovering, now, timing)
	if reason != nodeassistant.StaleAllowed {
		nodeassistant.LogStaleRejection(p.ID(), reason, quiet, n.logf)
		return false
	}
	status, since, ok := claudeTurn(n, p)
	if reason := nodeassistant.ClaudeEvidenceRejection(status, since, now, ok, timing, p.ID(), n.transcriptPath); reason != nodeassistant.StaleAllowed {
		nodeassistant.LogStaleRejection(p.ID(), reason, quiet, n.logf)
		return false
	}
	busy, held, ended := p.EndStaleTurn(out)
	if !ended { // it printed meanwhile, or something of its own began
		nodeassistant.LogStaleRejection(p.ID(), nodeassistant.StaleStateChanged, quiet, n.logf)
		return false
	}
	quiet = p.Quiet()
	n.logf("assistant %s: working (busy %v, %d messages held) with nothing printed for %s, but Claude Code says %s since %s and the transcript's turn ended: the turn is over",
		short(p.ID()), busy, held, quiet.Round(time.Second), status, since.UTC().Format(time.RFC3339))
	return true
}

// maybeProbeStaleCodexTurn schedules read-only reconciliation. A separate
// recovery step can recycle a timed-out process once its inventory is known empty.
func (n *Node) maybeProbeStaleCodexTurn(p *nodeassistant.Process, timing nodeassistant.StaleTurnTiming) {
	n.mu.Lock()
	turn, due := p.CodexTurnDue(n.codexTurnOwned(p), n.execution().Input(), timing)
	n.mu.Unlock()
	if due {
		go n.probeStaleCodexTurnWith(p, turn, timing)
	}
}

// codexTurnOwned: p is its conversation's process and no recovery has its turn (n.mu held).
func (n *Node) codexTurnOwned(p *nodeassistant.Process) bool {
	return n.processes.Session(p.ID()) == p && n.recoveries().Of(p.ID()) == nil
}

func (n *Node) probeStaleCodexTurn(p *nodeassistant.Process, turn agentexec.QuietTurn) {
	n.probeStaleCodexTurnWith(p, turn, nodeassistant.DefaultStaleTurnTiming())
}

func (n *Node) probeStaleCodexTurnWith(p *nodeassistant.Process, turn agentexec.QuietTurn, timing nodeassistant.StaleTurnTiming) {
	defer p.CodexTurnProbed()
	probeCtx, cancel := context.WithTimeout(context.Background(), timing.ProbeTimeout())
	var (
		inProgress bool
		err        error
	)
	if p == nil || p.Codex() == nil {
		err = errors.New("no codex connection")
	} else {
		inProgress, err = p.Codex().ThreadInProgress(probeCtx)
	}
	cancel()

	decision := nodeassistant.ClassifyCodexProbeOutcome(inProgress, err, p.Quiet(), timing)
	switch {
	case decision.Reconcile():
		n.reconcileQuietCodexTurnWith(p, turn, timing)
	case decision.Recycle():
		n.recycleQuietCodexTurnWith(p, turn, timing)
	case decision.LogError():
		n.logf("assistant codex %s: thread/read failed during stale-turn probe: %s", short(p.ID()), redactCheck(err.Error()))
	}
}

func (n *Node) reconcileQuietCodexTurn(p *nodeassistant.Process, turn agentexec.QuietTurn) {
	n.reconcileQuietCodexTurnWith(p, turn, nodeassistant.DefaultStaleTurnTiming())
}

func (n *Node) reconcileQuietCodexTurnWith(p *nodeassistant.Process, turn agentexec.QuietTurn, timing nodeassistant.StaleTurnTiming) {
	unlock, ok := n.execution().Writes().TryTake(p.ID())
	if !ok {
		return
	}
	defer unlock()
	if !n.endQuietCodexTurn(p, turn, timing, false) {
		return
	}
	requestTaskSync(p)
	n.logf("assistant codex %s: thread/read confirmed the quiet turn ended", short(p.ID()))
	n.emitLive(p, "")
	n.notifySessions()
}

func (n *Node) recycleQuietCodexTurn(p *nodeassistant.Process, turn agentexec.QuietTurn) {
	n.recycleQuietCodexTurnWith(p, turn, nodeassistant.DefaultStaleTurnTiming())
}

func (n *Node) recycleQuietCodexTurnWith(p *nodeassistant.Process, turn agentexec.QuietTurn, timing nodeassistant.StaleTurnTiming) {
	const timeoutText = "Codex turn timed out after inactivity"
	ctx, cancel := context.WithTimeout(context.Background(), timing.ProbeTimeout())
	defer cancel()
	if !syncTasks(ctx, p) {
		return
	}
	unlock, ok := n.execution().Writes().TryTake(p.ID())
	if !ok {
		return
	}
	defer unlock()
	if !n.endQuietCodexTurn(p, turn, timing, true) {
		return
	}
	p.Stop()
	n.rememberAssistantExitError(p.ID(), timeoutText, proto.TurnErrorTransient, nil)
	n.clearTasks(p.ID())
	n.logf("assistant codex %s: thread/read timed out after %s of inactivity; recycled process with empty background inventory",
		short(p.ID()), p.Quiet().Round(time.Second))
	n.emitLive(p, "")
	n.notifySessions()
}

// endQuietCodexTurn ends p's quiet turn while p has the conversation; recycle takes p from it with the turn.
func (n *Node) endQuietCodexTurn(p *nodeassistant.Process, turn agentexec.QuietTurn, timing nodeassistant.StaleTurnTiming, recycle bool) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.processes.EndQuietCodexTurn(p, n.codexTurnOwned(p), n.execution().Input(), turn, timing, recycle) {
		return false
	}
	if recycle {
		p.KeepLaunch(&n.policy)
		n.seat().Forget(p, false) // n->k while Node.mu is held; p and c locks are released
	}
	return true
}

// ---- W12-2 adapters merged from assistant_w12_2_stale_forward.go ----

// w12ClaudeFileDeps gives the read of Claude's session file the node's config directories and file parser.
type w12ClaudeFileDeps struct {
	n *Node
	p *nodeassistant.Process
}

func (d w12ClaudeFileDeps) ProcessPID() int { return d.p.PID() }

func (d w12ClaudeFileDeps) ClaudeConfigDirs() []string {
	return d.n.claudeDirsOwner().ConfigDirs()
}

func (d w12ClaudeFileDeps) ParseSessionFile(path string, info os.FileInfo) (status, procStart string, updatedAt int64, ok bool) {
	c, parsed := d.n.cfiles.parse(path, info)
	if !parsed {
		return "", "", 0, false
	}
	return c.Status, c.ProcStart, c.StatusUpdatedAt, true
}

func (d w12ClaudeFileDeps) SameClaudeProcess(pid int, procStart string) bool {
	return sameProcess(pid, claudeFileStart(procStart))
}

var _ nodeassistant.ClaudeSessionFileDeps = w12ClaudeFileDeps{}
