package assistant

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/secretref"
)

// AwaitStart waits for a fresh process to signal ready, classifying an
// external launcher timeout or an early exit.
func (p *Process) AwaitStart(wait time.Duration) error {
	if p.ready == nil {
		return nil
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-p.ready:
		return nil
	case <-t.C:
		if proto.IsExternalLauncher(p.start.Launcher) {
			p.killGroup()
			return ExternalRefusal(context.Background(), "adapter_timeout")
		}
		return nil
	case <-p.exitCh:
	}
	select {
	case <-p.ready: // it printed and then exited: it did start
		return nil
	default:
	}
	return p.StartFailure()
}

// StartFailure is the error for a fresh process that exited before it started:
// how long it lived and its last stderr lines. It waits a little for the
// process and its stderr to be drained first.
func (p *Process) StartFailure() error {
	select {
	case <-p.exitCh:
	case <-time.After(time.Second):
	}
	if done := p.stderrDone; done != nil {
		select {
		case <-done:
		case <-time.After(500 * time.Millisecond):
		}
	}
	lines := p.stderrLines()
	tail := strings.Join(lines, " | ")
	if proto.IsExternalLauncher(p.start.Launcher) {
		code := "adapter_unavailable"
		if len(lines) > 0 {
			code = localext.AdapterStderrCode(lines[len(lines)-1])
		}
		if code == "" {
			code = "adapter_unavailable"
		}
		return ExternalRefusal(context.Background(), code)
	}
	if tail == "" {
		tail = "\u6ca1\u6709\u8f93\u51fa"
	}
	// The error reaches the client and the log: keys are masked, the
	// conversation's id, which looks like one, is not.
	id := p.ID()
	if id == "" {
		id = "\x00"
	}
	tail = strings.ReplaceAll(secretref.MaskFreeText(strings.ReplaceAll(tail, id, "\x00")), "\x00", id)
	return fmt.Errorf("%s \u6ca1\u6709\u542f\u52a8\u8d77\u6765\uff08%s \u540e\u9000\u51fa\uff09\uff0c\u6d88\u606f\u6ca1\u6709\u9001\u8fbe\uff1a%s",
		p.start.Launcher, time.Since(p.start.Born).Round(100*time.Millisecond), tail)
}

// RefusedSessionID recognizes Claude's startup refusal for the process id.
// The runner can report exit while the node is still processing its last
// stdout line, so wait for the reader before deciding the CLI never started.
func (p *Process) RefusedSessionID() bool {
	if p.Alive() || p.HasStarted() {
		return false
	}
	if !nodekit.ClaudeSessionIDInUse(p.ID(), p.stderrLines()) {
		return false
	}
	select {
	case <-p.stdoutRead():
		return !p.HasStarted()
	case <-time.After(500 * time.Millisecond):
		return false
	}
}

// MissingCommand reports whether the process exited because its shell found
// no such command (exit 127 / "command not found").
func (p *Process) MissingCommand() bool {
	select {
	case <-p.exitCh:
	default:
		return false
	}
	if p.runner != nil && p.runner.ExitStatus() == 127 {
		return true
	}
	if p.cmd != nil && p.cmd.ProcessState != nil && p.cmd.ProcessState.ExitCode() == 127 {
		return true
	}
	for _, line := range p.stderrLines() {
		if strings.Contains(line, "command not found") {
			return true
		}
	}
	return false
}

// StartRefusal codes a failed start as a missing Claude/launcher command when
// the stderr makes that plain; otherwise it returns err unchanged.
func (p *Process) StartRefusal(err error) error {
	tail := p.stderrLines()
	code := nodekit.MissingFrom(p.start.Launcher, tail, p.MissingCommand())
	if code == "" {
		return err
	}
	fields := map[string]string{"delivered": "none", "launcher": p.start.Launcher}
	if program, ok := nodekit.LocalProgramMissing(p.start.Launcher, tail); ok {
		fields["program"] = program
	}
	data, _ := json.Marshal(fields)
	return &rpc.Error{Code: code, Message: err.Error(), Data: data}
}

// WatchStderr scans an assistant process's stderr, redacting and logging error
// lines and keeping the sanitized tail on the process for startup failure
// reporting. The node adapter closes the process stderr-done channel when the
// pipe ends.
func (p *Process) WatchStderr(logger *log.Logger, stderr io.ReadCloser) {
	id, launcher, born := p.ID(), p.start.Launcher, p.start.Born
	if p.stderrDone != nil {
		defer close(p.stderrDone)
	}
	defer stderr.Close()
	var tail []string
	sc := bufio.NewScanner(stderr)
	for sc.Scan() {
		l := sc.Text()
		if proto.IsExternalLauncher(launcher) {
			l = localext.AdapterStderrCode(l)
			if l == "" {
				continue
			}
		}
		if strings.Contains(l, "rror") {
			logger.Printf("assistant %s: %s", firstN(id, 8), secretref.MaskFreeText(l))
		}
		if clean := strings.TrimSpace(stripANSI(l)); clean != "" {
			tail = append(tail, clean)
			if len(tail) > assistantStderrTail {
				tail = tail[1:]
			}
			p.keepStderr(tail)
		}
	}
	if err := sc.Err(); err != nil {
		logger.Printf("assistant %s: stderr read: %v", firstN(id, 8), err)
		_, _ = io.Copy(io.Discard, stderr)
	}
	stopReason := p.LastState().StopReason
	if stopReason != "" {
		logger.Printf("assistant %s: stopped by node after %s: %s", shortID(p.ID()), time.Since(born).Round(time.Millisecond), stopReason)
		return
	}
	if lived := time.Since(born); lived < assistantEarlyExit && len(tail) > 0 {
		logger.Printf("assistant %s: %s exited %s after it started: %s",
			firstN(id, 8), launcher, lived.Round(time.Millisecond), strings.Join(tail, " | "))
	}
}

// CheckFirstTurn reports whether a local launcher's new conversation ended
// its first turn without leaving its record in the chosen directory. It
// consumes the pending check once.
func (p *Process) CheckFirstTurn() (string, bool) {
	dir, note, ok := p.firstTurnOwed()
	if !ok {
		return "", false
	}
	for deadline := time.Now().Add(localRecordWait); !nodekit.ClaudeProfileHasTranscript(dir, p.ID(), nil); {
		if time.Now().After(deadline) {
			return note, true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return "", false
}

func firstN(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// shortID is id as logs show it.
func shortID(id string) string { return firstN(id, 8) }
