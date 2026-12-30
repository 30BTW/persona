// Wave 12-2 guest socket-caller and visitor-session core: PID lineage
// classification, guest/visitor command attribution and the local launcher
// bootstrap eligibility. The node root keeps the Node methods, process types
// and locking; root-only process pointers cross as the raw field of the
// bootstrap projection.
package assistant

import (
	"context"
	"net"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/node/nodekit"
	execassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
)

// W122GuestProcessDeps is the node lineage and visitor surface these checks use.
type W122GuestProcessDeps interface {
	W122GuestSessionDeps

	AssistantCaller(c net.Conn) (id string, ok bool)
	AssistantOriginInLine(line []int) (id string, local, ok bool)
	PeerPID(c net.Conn) (int, error)
	Lineage(pid int) []int
	RuntimesPresent() bool
	RuntimeWorkerInLine(line []int) (id string, ok bool)
	LocalAssistantIn(line []int) bool
	ClaudeOrPaneForPID(pid int) bool
	RuntimeAssistantIn(line []int) bool
	ClosedRuntimeWorkerCaller(c net.Conn) bool
	RecordsLoaded() bool

	SessionProcReady(id string) bool
	VisitorsNow() (nodekit.VisitorProcesses, bool)
	TerminalsStarted() bool
	RefreshHosts(ctx context.Context) error
	LocalLineRoots(line []int) ([]int, map[int]string)
	ClaudeSessionForPID(pid int) (string, bool)
	PaneCallersForPID(pid int) []string
	HasKnownPanes(pid int) bool
	// SessionOfProcess is the session that process pid alone runs, and its runtime's process.
	SessionOfProcess(pid int) (session string, runtime int)
	MatchingVisitorAgent(line []int) string

	RuntimeConnPID(h any) int
	RuntimeConnID(h any) string
	RuntimeOwns(h any, id string) bool
	PaneCaller(pane string) string
	TaskCodexCaller(thread string) string

	BootstrapProc(id string) *Process
	ManagedLauncher(name string) bool
}

// W122GuestCaller reports whether the socket peer runs inside a guest process tree.
func W122GuestCaller(d W122GuestProcessDeps, c net.Conn) bool {
	if id, ok := d.AssistantCaller(c); ok && id != "" {
		if guest, _, _, _, _ := d.GuestSessionInfo(id, ""); guest {
			return true
		}
	}
	if c == nil || !d.RuntimesPresent() {
		return false
	}
	pid, err := d.PeerPID(c)
	if err != nil {
		return false
	}
	if id, ok := d.RuntimeWorkerInLine(d.Lineage(pid)); ok && id != "" {
		guest, _, _, _, _ := d.GuestSessionInfo(id, "")
		return guest
	}
	return false
}

// W122GuestPeerInTree reports whether the peer descends from an
// assistant process, assistant-capable runtime host or tracked runtime worker.
func W122GuestPeerInTree(d W122GuestProcessDeps, c net.Conn) bool {
	if c == nil {
		return false
	}
	pid, err := d.PeerPID(c)
	if err != nil {
		return false
	}
	line := d.Lineage(pid)
	if d.LocalAssistantIn(line) {
		return true
	}
	if slices.ContainsFunc(line[1:], d.ClaudeOrPaneForPID) {
		return true
	}
	if d.RuntimesPresent() {
		if d.RuntimeAssistantIn(line) {
			return true
		}
		if _, ok := d.RuntimeWorkerInLine(line); ok {
			return true
		}
	}
	return false
}

// W122GuestOrUnloadedCaller guards sensitive endpoints against
// guest/visitor workers while hub state is still loading.
func W122GuestOrUnloadedCaller(d W122GuestProcessDeps, ctx context.Context, c net.Conn) bool {
	if W122GuestCaller(d, c) || d.ClosedRuntimeWorkerCaller(c) || W122GuestVisitorCommand(d, c) {
		return true
	}
	if !d.StatePresent() || d.RecordsLoaded() || !W122GuestPeerInTree(d, c) {
		return false
	}
	if err := d.AwaitStateLoaded(ctx); err != nil {
		return true
	}
	return W122GuestCaller(d, c) || d.ClosedRuntimeWorkerCaller(c) || W122GuestVisitorCommand(d, c)
}

// W122GuestVisitorCommand reports whether the peer is a command in a visitor session.
func W122GuestVisitorCommand(d W122GuestProcessDeps, c net.Conn) bool {
	id, unsure := W122GuestRequestOf(d, c, 1)
	return len(unsure) > 0 || id != "" && d.SessionProcReady(id)
}

// W122GuestRequestOf is W122GuestVisitorIn for the peer process or its parents alone.
func W122GuestRequestOf(d W122GuestProcessDeps, c net.Conn, from int) (session string, unsure []string) {
	if pid, err := d.PeerPID(c); err == nil {
		return W122GuestVisitorIn(d, d.Lineage(pid), from, 0)
	}
	return "", nil
}

// W122GuestVisitorIn attributes a process lineage to a visitor session, or reports the
// sessions it may belong to. from is where in line a session may run; below a
// visitor's program the attribution is the visitor's or unsure, never the owner's.
func W122GuestVisitorIn(d W122GuestProcessDeps, line []int, from, self int) (session string, unsure []string) {
	session, unsure = W122GuestVisitorAbove(d, line[min(from, len(line)):], self)
	left, may := nodekit.VisitorLeft(line, d.IsVisitorSession, d.HasKnownPanes)
	if left != "" || session == "" && len(unsure) == 0 {
		return left, may
	}
	return session, unsure
}

// W122GuestVisitorAbove is W122GuestVisitorIn by the sessions known to run in line.
func W122GuestVisitorAbove(d W122GuestProcessDeps, line []int, self int) (session string, unsure []string) {
	at, live := d.VisitorsNow()
	if !live && !slices.ContainsFunc(line, func(pid int) bool {
		id, _ := d.SessionOfProcess(pid)
		return d.IsVisitorSession(id)
	}) {
		return "", nil
	}
	if d.TerminalsStarted() {
		_ = d.RefreshHosts(context.Background())
	}
	delete(at, self)
	line, roots := d.LocalLineRoots(line)
	for _, pid := range line {
		ids := []string{roots[pid]}
		if c, ok := d.ClaudeSessionForPID(pid); ok {
			ids = append(ids, c)
		}
		for _, pane := range d.PaneCallersForPID(pid) {
			ids = append(ids, pane)
		}
		if i := slices.IndexFunc(ids, d.IsVisitorSession); i >= 0 {
			return ids[i], nil
		}
	}
	if id, ok := d.RuntimeWorkerInLine(line); ok && d.IsVisitorSession(id) {
		return id, nil
	}
	if id := d.MatchingVisitorAgent(line); id != "" {
		return id, nil
	}
	for i := len(line) - 1; i >= 0; i-- { // from the outside: a runtime inside a visitor's session does not say whose a process is
		id, runtime := d.SessionOfProcess(line[i])
		if in, unsure := at.Of(line[slices.Index(line, runtime)+1:]); id == "" || in != "" || len(unsure) > 0 {
			continue
		} else if d.IsVisitorSession(id) {
			return id, nil
		}
		delete(at, runtime) // the owner's: what else that runtime runs is not asking
	}
	return at.Of(line)
}

// W122GuestLauncherBootstrap decides whether c is the initial managed-launcher
// bootstrap of a local Claude guest and returns its process.
func W122GuestLauncherBootstrap(d W122GuestProcessDeps, ctx context.Context, c net.Conn, launcherName string) (*Process, bool) {
	if c == nil || strings.TrimSpace(launcherName) == "" {
		return nil, false
	}
	if err := d.AwaitStateLoaded(ctx); err != nil {
		return nil, false
	}
	if d.ClosedRuntimeWorkerCaller(c) {
		return nil, false
	}
	pid, err := d.PeerPID(c)
	if err != nil {
		return nil, false
	}
	id, local, ok := d.AssistantOriginInLine(d.Lineage(pid))
	if !ok || !local || id == "" {
		return nil, false
	}
	p := d.BootstrapProc(id)
	if p == nil || !p.start.Guest || p.start.Agent != "claude" || !p.Attributable() || p.HasStarted() || p.GuestLaunched() {
		return nil, false
	}
	if isGuest, _, kind, guestTools, _ := d.GuestSessionInfo(id, p.start.Cwd); !isGuest ||
		execassistant.CheckGuestToolsForKind(kind, guestTools) != nil {
		return nil, false
	}
	if p.start.Launcher == "" || p.start.Launcher == "claude" {
		return nil, false
	}
	if d.ManagedLauncher(p.start.Launcher) && launcherName != p.start.Launcher {
		return nil, false
	}
	return p, true
}
