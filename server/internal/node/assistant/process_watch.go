package assistant

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

// ShellReadyLine is what an interactive shell prints once its rc files ran, before it runs the launcher.
const ShellReadyLine = "__PERSONA_ASSISTANT_SHELL_READY__"

// groupSweep is how long what is left of an ended process's group gets to go.
const groupSweep = time.Second

// log says on p's connection what went wrong with p.
func (p *Process) log(format string, args ...any) {
	if on := p.Connection(); on != nil {
		on.AssistantLog(format, args...)
	}
}

// Watch reads what p prints and waits for its exit from here on, for the connection p is on at each moment. release
// lets go, in order, of what p's start prepared, once p ended. Before it whoever is to find p must be able to: p's
// first lines and its first tool call may come at once, and it must be on a connection.
func (p *Process) Watch(release ...func()) {
	p.atEnd = release
	started := p.events(nil)
	go p.watchStderr()
	go p.Read(started, p.runner.Stdout())
	go p.watchExit(started, p.runner.Wait)
}

func (p *Process) watchStderr() {
	if p.cx != nil {
		p.WatchCodexStderr(p.log, p.start.Agent, p.cx.key, p.runner.Stderr())
		return
	}
	p.WatchStderr(func(string, ...any) {}, p.runner.Stderr()) // the runner logs it already
}

// Read takes what p prints until its output ends. started hears of it as long as p is on no connection.
func (p *Process) Read(started ProcessEvents, r io.Reader) {
	if p.cx != nil {
		p.readCodex(started, r, DefaultCodexLineMax)
		return
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	// While a line is handled (a result's transcript refresh and pushes can take a while), the ones behind it wait in
	// the pipe: the process is not quiet until the reader is back at the pipe (Quiet).
	for ; sc.Scan(); p.lineRead() {
		p.reading.Add(1)
		line := sc.Bytes()
		if string(line) == ShellReadyLine {
			p.ShellReady()
			p.log("assistant %s: shell initialization completed elapsed_ms=%d", shortID(p.ID()), time.Since(p.start.Born).Milliseconds())
			continue
		}
		if len(line) == 0 || line[0] != '{' { // interactive zsh may print banners
			continue
		}
		p.Printed()
		p.events(started).AssistantLine(p, line)
	}
	if sc.Err() == nil {
		p.stdoutDone.Close() // once, however many readers reached an end (a test feeds a started process its lines)
	}
	p.stopUnread(shortID(p.ID()), sc.Err())
}

// LineStarts has p count as started by a line of kind. A supervision round and a resume at an anchor start with their
// system/init only; and what an interactive Claude Code's bridge says before it runs either mode, or as it falls back
// (fellBack), is no start: the print-mode command's own first line is, and one that exits before printing any fails
// the start as it would without the bridge.
func (p *Process) LineStarts(kind string, fellBack bool) {
	if p.start.Round || p.start.RequireInit || p.start.TUI && fellBack ||
		kind == tuisubmit.WaitingType || kind == "persona_input_delivery" || kind == "persona_input_recovery_warning" {
		return
	}
	p.Started()
}

// readCodex takes everything the app-server writes: responses, notifications, and requests to us (approvals…).
func (p *Process) readCodex(started ProcessEvents, r io.Reader, maxLine int) {
	err := ScanCodexJSONLines(r, maxLine, func(line []byte) {
		var m agentexec.CodexMessage
		if json.Unmarshal(line, &m) == nil {
			p.cx.receive(m, started, line)
		}
	})
	p.stopUnread("codex "+p.cx.key, err)
}

// watchExit waits for p to end: a process started here, or one taken over from an earlier node process. One handed over
// to the next node process never ends here: its wait never returns.
func (p *Process) watchExit(started ProcessEvents, wait func() error) {
	defer p.ExitHandled()
	err := wait()
	p.WaitedFor() // before anything slower: the pid is free for the system to reuse from here on
	p.events(started).AssistantExited(p, err)
}

// CleanUp lets go of what p's start held, once p ended and is in no table any more: whatever is left of its group, its
// proxy's listener, its gate addresses and its private files. Exited closes at its end.
func (p *Process) CleanUp() {
	if p.cacheProxy != nil {
		p.cacheProxy.CloseListener()
	}
	if proto.IsExternalLauncher(p.start.Launcher) {
		if !osproc.SweepGroup(p.PID(), groupSweep) {
			p.log("assistant %s: external process group cleanup budget exhausted", shortID(p.ID()))
		}
	} else if p.runner == nil && p.Stopped() {
		osproc.SweepGroup(p.PID(), groupSweep)
	}
	for _, release := range p.atEnd {
		release()
	}
	RemoveCategoriesFile(p.start.CategoriesFile)
	if p.cx != nil {
		p.cx.Exited()
	}
	p.Ended()
}

// stopUnread records the first stdout-read error under the process
// lock and stops a process whose output the node can no longer read (a line
// longer than the scanner's buffer: a big image or tool result). Nobody drains
// its stdout any more, so it would block on its next write and never exit,
// leaving its conversation busy for good; stopped, its exit watcher cleans up.
// os.ErrClosed is the pipe closed by cmd.Wait: the process has already exited.
func (p *Process) stopUnread(name string, err error) {
	if err == nil || errors.Is(err, os.ErrClosed) {
		return
	}
	p.log("assistant %s: stdout read: %v", name, err)
	p.mu.Lock()
	if p.unreadErr == nil {
		p.unreadErr = err
	}
	p.mu.Unlock()
	p.Stop()
}
