package light

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/osproc"
)

const (
	paseoBridgeTail         = 50
	defaultPaseoRestartMin  = time.Second
	defaultPaseoRestartMax  = time.Minute
	defaultPaseoSteady      = 5 * time.Minute
	defaultPaseoStopWait    = 3 * time.Second
	defaultPaseoConnectWait = 30 * time.Second
)

// PaseoBridgeArgs builds the Paseo bridge argv after the JavaScript runtime. The node's mcp.json gives each new
// Agent its Persona tools, and --allow-tools grants the Agent's own tools without a card.
func PaseoBridgeArgs(dir, socket, mcpConfig, home string) []string {
	return []string{filepath.Join(dir, "paseo", "bridge.mjs"), "--socket", socket, "--paseo-home", home,
		"--mcp-config", mcpConfig,
		"--allow-tools", strings.Join(compat.MCPAllowedToolNames(assistantwire.AgentOwnTools), ",")}
}

// PaseoExited is a Paseo bridge run that ended by itself: how it exited (nil for status 0), for the log, and what
// the bridge printed about it (BridgeErrorLines), for node.info.
type PaseoExited struct {
	err  error
	said string
}

// NewPaseoExited constructs a PaseoExited error.
func NewPaseoExited(err error, said string) error {
	return &PaseoExited{err: err, said: said}
}

func (e *PaseoExited) Error() string {
	if e.err != nil {
		return "exited: " + e.err.Error()
	}
	return "exited"
}

func (e *PaseoExited) Unwrap() error { return e.err }

// PaseoFailure returns why a Paseo bridge run failed, for node.info: the error lines printed by the bridge when
// present ("exited: exit status 1" says nothing), else the error text itself.
func PaseoFailure(err error) string {
	var exited *PaseoExited
	if errors.As(err, &exited) && exited.said != "" {
		return exited.said
	}
	return err.Error()
}

// PaseoMonitor holds the per-host runtime diagnostics, restart/backoff loop, and child-process runner for the
// Paseo bridge without package-level mutable timing globals.
type PaseoMonitor struct {
	mu          sync.Mutex
	status      string
	since       time.Time
	tail        []string
	restartMin  time.Duration
	restartMax  time.Duration
	steady      time.Duration
	stopWait    time.Duration
	connectWait time.Duration
	connectSet  bool
	now         func() time.Time
	after       func(time.Duration) <-chan time.Time
}

// NewPaseoMonitor creates a PaseoMonitor with production defaults.
func NewPaseoMonitor() *PaseoMonitor {
	return &PaseoMonitor{}
}

func (m *PaseoMonitor) effectiveRestartMin() time.Duration {
	if m.restartMin > 0 {
		return m.restartMin
	}
	return defaultPaseoRestartMin
}

func (m *PaseoMonitor) effectiveRestartMax() time.Duration {
	if m.restartMax > 0 {
		return m.restartMax
	}
	return defaultPaseoRestartMax
}

func (m *PaseoMonitor) effectiveSteady() time.Duration {
	if m.steady > 0 {
		return m.steady
	}
	return defaultPaseoSteady
}

func (m *PaseoMonitor) effectiveStopWait() time.Duration {
	if m.stopWait > 0 {
		return m.stopWait
	}
	return defaultPaseoStopWait
}

func (m *PaseoMonitor) effectiveConnectWait() time.Duration {
	if m.connectSet {
		return m.connectWait
	}
	return defaultPaseoConnectWait
}

func (m *PaseoMonitor) clockNow() time.Time {
	m.mu.Lock()
	fn := m.now
	m.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return time.Now()
}

func (m *PaseoMonitor) clockAfter(d time.Duration) <-chan time.Time {
	m.mu.Lock()
	fn := m.after
	m.mu.Unlock()
	if fn != nil {
		return fn(d)
	}
	return time.After(d)
}

// SetRestartMin overrides the initial restart backoff wait (used in tests).
func (m *PaseoMonitor) SetRestartMin(d time.Duration) {
	m.mu.Lock()
	m.restartMin = d
	m.mu.Unlock()
}

// SetConnectWait overrides how long a running bridge may stay unconnected before Note reports it (0 reports immediately).
func (m *PaseoMonitor) SetConnectWait(d time.Duration) {
	m.mu.Lock()
	m.connectWait = d
	m.connectSet = true
	m.mu.Unlock()
}

// SetClock overrides the clock and backoff wait function (used in tests).
func (m *PaseoMonitor) SetClock(now func() time.Time, after func(time.Duration) <-chan time.Time) {
	m.mu.Lock()
	m.now = now
	m.after = after
	m.mu.Unlock()
}

// Reset clears diagnostics before starting a fresh supervision loop.
func (m *PaseoMonitor) Reset() {
	m.mu.Lock()
	m.status = ""
	m.since = time.Time{}
	m.tail = nil
	m.mu.Unlock()
}

// MarkRunning marks a bridge run that started (on) or ended (off): its lines are kept from the start.
func (m *PaseoMonitor) MarkRunning(on bool) {
	now := m.clockNow()
	m.mu.Lock()
	if on {
		m.since, m.tail = now, nil
	} else {
		m.since = time.Time{}
	}
	m.mu.Unlock()
}

// AddLine appends a line printed by the running bridge to the bounded tail buffer.
func (m *PaseoMonitor) AddLine(line string) {
	m.mu.Lock()
	if len(m.tail) == paseoBridgeTail {
		m.tail = append(m.tail[:0], m.tail[1:]...)
	}
	m.tail = append(m.tail, line)
	m.mu.Unlock()
}

// TailLen returns the number of retained bridge output lines.
func (m *PaseoMonitor) TailLen() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.tail)
}

// ClearTail clears the retained bridge output lines.
func (m *PaseoMonitor) ClearTail() {
	m.mu.Lock()
	m.tail = nil
	m.mu.Unlock()
}

// SetStatus records the latest bridge failure reason.
func (m *PaseoMonitor) SetStatus(s string) {
	m.mu.Lock()
	m.status = s
	m.mu.Unlock()
}

// Note computes node.info's note when Paseo answers while its bridge is not connected. Returns "" when active is false
// or the bridge still has time to connect.
func (m *PaseoMonitor) Note(active bool) string {
	if !active {
		return ""
	}
	now := m.clockNow()
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case !m.since.IsZero() && now.Sub(m.since) >= m.effectiveConnectWait():
		if line := LastBridgeLine(m.tail); line != "" {
			return i18n.T(i18n.Default, "node-engine.paseo_not_connected_why", i18n.Args{"reason": line})
		}
		return i18n.T(i18n.Default, "node-engine.paseo_not_connected")
	case m.status != "":
		return i18n.T(i18n.Default, "node-engine.paseo_unreachable", i18n.Args{"reason": m.status})
	}
	return ""
}

// Loop runs run until ctx ends, retrying with exponential backoff and resetting after a steady run.
func (m *PaseoMonitor) Loop(ctx context.Context, run func(context.Context) error, logf func(string, ...any)) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	m.mu.Lock()
	wait := m.effectiveRestartMin()
	m.mu.Unlock()
	for ctx.Err() == nil {
		started := m.clockNow()
		err := run(ctx)
		if ctx.Err() != nil {
			return
		}
		m.mu.Lock()
		minWait, maxWait, steady := m.effectiveRestartMin(), m.effectiveRestartMax(), m.effectiveSteady()
		m.mu.Unlock()
		if m.clockNow().Sub(started) > steady {
			wait = minWait
		}
		if err != nil {
			m.SetStatus(PaseoFailure(err))
			logf("paseo bridge: %v (again in %s)", err, wait)
		}
		select {
		case <-ctx.Done():
			return
		case <-m.clockAfter(wait):
		}
		wait = min(wait*2, maxWait)
	}
}

// RunChild starts and supervises one Paseo bridge command until it exits or ctx is canceled.
func (m *PaseoMonitor) RunChild(ctx context.Context, cmd *exec.Cmd, logf func(string, ...any)) error {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	cmd.SysProcAttr = osproc.GroupAttr()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = cmd.Stdout
	// Held open while the bridge runs: it exits when this ends, so a killed node leaves no bridge behind.
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	defer stdin.Close()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start: %w", err)
	}
	m.MarkRunning(true)
	defer m.MarkRunning(false)
	logf("paseo bridge: running (pid %d)", cmd.Process.Pid)
	logged := make(chan struct{})
	go func() {
		defer close(logged)
		LogLines(out, func(line string) {
			logf("paseo bridge: %s", line)
			m.AddLine(line)
		})
	}()
	exited := make(chan error, 1)
	go func() {
		<-logged
		exited <- cmd.Wait()
	}()
	select {
	case err := <-exited:
		m.mu.Lock()
		said := BridgeErrorLines(m.tail)
		m.mu.Unlock()
		return NewPaseoExited(err, said)
	case <-ctx.Done():
		m.mu.Lock()
		stopWait := m.effectiveStopWait()
		m.mu.Unlock()
		_ = osproc.StopGroup(cmd.Process.Pid, false)
		select {
		case <-exited:
		case <-time.After(stopWait):
			_ = osproc.StopGroup(cmd.Process.Pid, true)
			<-exited
		}
		return ctx.Err()
	}
}
