package claude

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/procinfo"
)

// SystemWriterPort adapts the takeover writer flow to this computer's
// processes and Claude's sessions registry. The only supplied operation is
// the process-argv reader, which the node already owns for its inventory and
// platform-specific PEB/proc implementations; all other reads use the shared
// OS helpers directly.
type SystemWriterPort struct {
	processArgv func(pid int) ([]string, error)
}

// NewSystemWriterPort builds the live process adapter.
func NewSystemWriterPort(processArgv func(pid int) ([]string, error)) SystemWriterPort {
	return SystemWriterPort{processArgv: processArgv}
}

// TakeoverStopSupported reports whether this platform can stop a live writer.
const TakeoverStopSupported = runtime.GOOS == "linux" || runtime.GOOS == "darwin"

func (SystemWriterPort) StopSupported() bool { return TakeoverStopSupported }

func (SystemWriterPort) Alive(pid int) bool     { return osproc.Alive(pid) }
func (SystemWriterPort) AliveMine(pid int) bool { return osproc.AliveMine(pid) }
func (SystemWriterPort) StartMark(pid int) string {
	return procinfo.StartMark(pid)
}
func (SystemWriterPort) ProcGone(pid int, start string) bool {
	return hostproc.ProcGone(pid, start)
}
func (SystemWriterPort) FileStart(procStart string) string {
	return hostproc.ClaudeFileStart(procStart)
}
func (p SystemWriterPort) ProcessArgv(pid int) ([]string, error) {
	if p.processArgv == nil {
		return nil, errors.New("process argv reader is not configured")
	}
	return p.processArgv(pid)
}
func (SystemWriterPort) IsClaudeCmd(argv []string) bool { return IsClaudeCmd(argv) }
func (SystemWriterPort) SameProcess(pid int, start string) bool {
	return hooks.ProcessAlive(pid, start, procinfo.StartMark, osproc.AliveMine)
}
func (SystemWriterPort) Sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// ReadProcess decodes the fields of one sessions/<pid>.json the writer scan
// uses. The rest of the record belongs to the node's live-process view.
func (SystemWriterPort) ReadProcess(path string) (TakeoverProcess, error) {
	f, err := os.Open(path)
	if err != nil {
		return TakeoverProcess{}, err
	}
	defer f.Close()
	var c struct {
		SessionID           string `json:"sessionId"`
		Entrypoint          string `json:"entrypoint"`
		Cwd                 string `json:"cwd"`
		Name                string `json:"name"`
		NameSource          string `json:"nameSource"`
		Kind                string `json:"kind"`
		Status              string `json:"status"`
		StatusUpdatedAt     int64  `json:"statusUpdatedAt"`
		ParkedJobID         string `json:"parkedJobId"`
		JobID               string `json:"jobId"`
		Spare               bool   `json:"spare"`
		StartedAt           int64  `json:"startedAt"`
		ProcStart           string `json:"procStart"`
		MessagingSocketPath string `json:"messagingSocketPath"`
		PeerProtocol        int    `json:"peerProtocol"`
		Tmux                string `json:"tmux"`
	}
	if err := json.NewDecoder(io.LimitReader(f, FileMaxBytes)).Decode(&c); err != nil {
		return TakeoverProcess{}, err
	}
	return NewTakeoverProcess(c.SessionID, c.Entrypoint, c.Spare, c.ParkedJobID,
		c.Kind, c.ProcStart, c.StartedAt), nil
}

var _ TakeoverWriterPort = SystemWriterPort{}
