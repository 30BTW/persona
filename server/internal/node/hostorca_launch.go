package node

import (
	"context"
	"path/filepath"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/inputbox"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/node/taskworkspace/local/managedworkspace"
)

func (h orcaLocal) TaskWorkspace(ctx context.Context) string {
	if task := taskSpaceIn(ctx, h.orcaHost); task != nil {
		return task.id
	}
	return ""
}

func (orcaLocal) TypingPane(ctx context.Context) string  { return startTypingOf(ctx) }
func (orcaLocal) BackendLaunch(ctx context.Context) bool { return localws.LaunchFrom(ctx) != nil }

func (orcaLocal) WindowsShell() (string, error) { return windowsLoginShell() }
func (orcaLocal) DirectoryCommand(dir, command string) string {
	return localDirectoryCommand(dir, command)
}
func (orcaLocal) Quote(value string) string { return shellQuote(value) }
func (orcaLocal) NewID() string             { return newUUID() }

func (h *orcaHost) launchable(pane host.PaneRef) bool { return h.Launchable(pane) }

func orcaLaunchPath(path string) string    { return orcahost.LaunchPath(path) }
func orcaCanAutoRegister(path string) bool { return orcahost.CanAutoRegister(path, realPath) }

// backendAgentCwd is the working directory to attest for a backend launch.
// Keep Agent.Cwd as the Orca worktree path for terminal and workspace placement.
func (n *Node) backendAgentCwd(ctx context.Context, a host.Agent, fresh bool) string {
	pane := host.ParsePane(a.PaneID)
	if pane.Kind != host.Orca {
		return a.Cwd
	}
	if a.ForegroundCwd == "" && runtime.GOOS == "darwin" {
		// macOS ps finds the foreground process but does not report its directory.
		if h, ok := n.hosts.Get(host.Orca).(*orcaHost); ok {
			a.ForegroundCwd = h.ForegroundProcessCwd(ctx, pane.ID, a.Agent, fresh)
		}
	}
	if cwd := paneDir(a); cwd != "" {
		return filepath.Clean(cwd)
	}
	return ""
}

func (n *Node) reportedAgentCwd(ctx context.Context, id string, a host.Agent) string {
	if host.ParsePane(a.PaneID).Kind == host.Orca {
		if st, ok := n.state.Get(id); ok && st.OrcaBackendWorkspace() {
			return n.backendAgentCwd(ctx, a, false)
		}
	}
	return a.Cwd
}

// orcaTTYSize reads the window size of the terminal a process runs on (tests read the fake's size instead).
var orcaTTYSize = herdr.TTYSize

func (h orcaLocal) TerminalSize(ctx context.Context, pid int) (int, int, error) {
	if h.termSize != nil {
		return h.termSize(ctx, pid)
	}
	return orcaTTYSize(ctx, pid)
}

func (h *orcaHost) PinBox(ctx context.Context, pane host.PaneRef) (inputbox.Pinned, error) {
	return h.Host.PinBox(ctx, pane)
}

func (h orcaLocal) ForgetOwner(key string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.agentTabs, key)
}

func (h *orcaHost) guardedClose(ctx context.Context, pane host.PaneRef, before func() error) error {
	return h.GuardedClose(ctx, pane, before)
}

func orcaKeyBytes(key string) (string, bool) { return orcahost.KeyBytes(key) }

var _ host.QuickScreen = (*orcaHost)(nil)

// orcaScreenRefresh: a watched Orca screen may be read this often. One read is one request on the local socket that
// Orca answers from its own emulator's state, a fraction of a millisecond of its time (measured, #17048).
const orcaScreenRefresh = 250 * time.Millisecond

// ScreenRefresh: Orca's screen read is cheap (orcaScreenRefresh).
func (h *orcaHost) ScreenRefresh() time.Duration { return orcaScreenRefresh }

func (orcaLocal) ResumeThread(pid int) (string, error) {
	argv, err := orcaUpdateArgv(pid)
	if err != nil {
		return "", err
	}
	_, thread := doctor.UpdateRemoteResume(argv)
	return thread, nil
}

// orcaUpdateArgv reads a process's kernel argv for the update inventory's Orca read (tests swap in a fake table).
var orcaUpdateArgv = updateProcessArgv

// orcaUpdateRead: Orca is one of the configured hosts, so the update inventory reads it (SnapshotForUpdate), its chats
// included.
func (n *Node) orcaUpdateRead() bool {
	if n.hosts == nil {
		return false
	}
	for _, h := range n.hosts.All() {
		if _, ok := h.(*orcaHost); ok {
			return true
		}
	}
	return false
}

func (orcaLocal) RealPath(path string) string { return realPath(path) }
func (orcaLocal) Git(ctx context.Context, dir string, args ...string) (string, error) {
	return git(ctx, dir, args...)
}
func (orcaLocal) AddWorktree(ctx context.Context, dir string, args ...string) (string, error) {
	return gitTimed(ctx, dir, 2*time.Minute, args...)
}
func (orcaLocal) WorktreeError(ctx context.Context, key string, args ...i18n.Args) error {
	return composerError(ctx, key, args...)
}

func findGitRoot(path string) (string, error) { return orcahost.FindGitRoot(path) }
func isInsideOrEqual(sub, base string) bool   { return orcahost.IsInsideOrEqual(sub, base) }

func branchCheckedOutAt(ctx context.Context, dir, branch string) (string, error) {
	return managedworkspace.BranchCheckedOutAt(ctx, dir, branch, git)
}
