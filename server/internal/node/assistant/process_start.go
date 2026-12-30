package assistant

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/osproc"
)

const assistantEarlyExit = 30 * time.Second

const assistantStderrTail = 5

// ansiRe: terminal color and style sequences (an interactive zsh's prompt plugins print them on stderr).
var ansiRe = lazyre.New(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

// localRecordWait is how long after a first turn's result the transcript may still be on its way to disk.
const localRecordWait = 2 * time.Second

// stderrLines are the last lines p printed on stderr.
func (p *Process) stderrLines() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.stderrTail)
}

func (p *Process) keepStderr(tail []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stderrTail = slices.Clone(tail)
}

// stdoutRead closes once everything p printed is read, nil when p came from an earlier node.
func (p *Process) stdoutRead() <-chan struct{} {
	if p.stdoutDone == nil {
		return nil
	}
	return p.stdoutDone.Done()
}

// killGroup ends a direct child's process group at once: an external adapter's, which has no runner.
func (p *Process) killGroup() {
	if p.cmd != nil && p.cmd.Process != nil {
		_ = osproc.StopGroup(p.cmd.Process.Pid, true)
	}
}

func stripANSI(s string) string { return ansiRe.ReplaceAllString(s, "") }

// firstTurnOwed is what p's first turn owes (OwesFirstTurn), asked for once.
func (p *Process) firstTurnOwed() (dir, note string, owed bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	dir, note = p.firstTurnDir, p.firstTurnNote
	p.firstTurnDir, p.firstTurnNote = "", ""
	return dir, note, dir != ""
}
