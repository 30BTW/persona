// Package local executes managed task workspaces and Git worktrees on this computer.
//
//persona:layer application
package local

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/taskworkspace/local/managedworkspace"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// State belongs to one node. Mirror fetches and workspace preparation must
// share the same admission queue even when invoked through different RPCs.
type State struct {
	mirrors                   mirrorManager
	remoteFetches             remoteFetchCoordinator
	localObjectPreflights     localObjectPreflightCoordinator
	deletePreviews            deletePreviewStore
	buildCache                atomic.Bool
	worktreeCacheSweepRunning atomic.Bool
	scratchMu                 sync.Mutex
}

// Host supplies node policy, live observations and terminal operations.
type Host interface {
	RealPath(string) (string, error)
	VisiblePath(string) string
	OffLimits(string) error
	OffLimitsResolved(string) error
	GuardRepoPath(string, string) error
	GitIdentity(context.Context, string) (proto.RepositoryIdentity, error)
	ProcessBusy(context.Context, string) (bool, error)
	AgentRunningIn(string) (string, string, bool)
	WorkspaceTerminalIn(string) bool
	CheckoutOwner(string) string
	Refresh(context.Context) error
	RuntimeSessions() []proto.Session
	Sessions(context.Context) []proto.Session
	AgentCwd(context.Context, string, string) (string, bool)
	DesktopLauncher(string) bool
	StartFailed(error) bool
	LaunchStopped(context.Context, string, string, bool, bool) bool
	StartSession(context.Context, json.RawMessage) (*proto.Session, any, error)
	GitCall(context.Context, string, json.RawMessage) (any, error)
	LocalStatus(context.Context, string) (proto.WorktreeStatus, error)
	RemoveWorktree(context.Context, string) (proto.WorktreeRemoved, error)
	WorktreeOpened(context.Context, host.Host, *host.Created)
	Unsupported(host.Host) error
	PaneID(string) string
}

type Service struct {
	state                *State
	home, dir            string
	workDir              string
	workErr              error
	workResolved         bool
	legacyTaskWorkspaces bool
	legacyRepos          bool
	logger               *log.Logger
	sessionScoped        bool
	host                 Host
}

func New(state *State, home, dir string, logger *log.Logger, sessionScoped bool, host Host) *Service {
	return &Service{state: state, home: home, dir: dir, logger: logger, sessionScoped: sessionScoped, host: host}
}

// WithWorkDir sets an explicit work root override for scratch/, task-workspaces/, and repos/.
func (n *Service) WithWorkDir(dir string) *Service {
	if n != nil {
		n.workDir = strings.TrimSpace(dir)
		n.workErr = nil
		n.workResolved = false
	}
	return n
}

// WithWorkDirResolved supplies the node's startup-cached work-root resolution
// and pinned legacy control-directory flags so RPC handlers never re-validate
// PERSONA_WORK_DIR or split lock paths across two roots.
func (n *Service) WithWorkDirResolved(dir string, err error, legacyTaskWorkspaces, legacyRepos bool) *Service {
	if n != nil {
		n.workDir = dir
		n.workErr = err
		n.workResolved = true
		n.legacyTaskWorkspaces = legacyTaskWorkspaces
		n.legacyRepos = legacyRepos
	}
	return n
}

func isManagedWorkControl(name string) bool {
	return name == "task-workspaces" || name == "repos"
}

func dirNonEmpty(path string) bool {
	entries, err := os.ReadDir(path)
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	return err != nil || len(entries) > 0
}

func (n *Service) usesLegacyControl(name, state string) bool {
	if !isManagedWorkControl(name) {
		return false
	}
	if n.workResolved {
		if name == "task-workspaces" {
			return n.legacyTaskWorkspaces
		}
		return n.legacyRepos
	}
	return dirNonEmpty(filepath.Join(state, name))
}

func (n *Service) resolveWorkRoot() (workRoot, state string, separate bool, err error) {
	state = strings.TrimSpace(n.dir)
	if state == "" {
		state = identity.DataDir(n.home)
	}
	if n.workResolved {
		if n.workErr != nil {
			return "", state, true, n.workErr
		}
		if n.workDir == "" {
			return state, state, false, nil
		}
		return n.workDir, state, true, nil
	}
	if n.workDir != "" {
		clean, err := identity.ValidateWorkDirPath(n.workDir, n.home, state)
		if err != nil {
			return "", state, true, err
		}
		return clean, state, true, nil
	}
	wd, configured, err := identity.WorkDirForState(n.home, state)
	if err != nil {
		return "", state, true, err
	}
	if !configured {
		return state, state, false, nil
	}
	return wd, state, true, nil
}

func (s *State) EnableBuildCache(on bool) { s.buildCache.Store(on) }
func (s *State) BuildCacheEnabled() bool  { return s.buildCache.Load() }

// MirrorState provides a clock and fetch hook for integration tests.
func MirrorState(now func() time.Time, before func(context.Context, string) error) State {
	return State{mirrors: mirrorManager{now: now, beforeFetch: before}}
}

func (s *State) SetMirrorFetchTimeout(timeout time.Duration) { s.mirrors.fetchTimeout = timeout }

func (n *Service) logf(format string, args ...any) {
	if n.logger != nil {
		n.logger.Printf(format, args...)
	}
}

func (n *Service) agentRunsIn(dir string) bool { _, _, ok := n.host.AgentRunningIn(dir); return ok }
func realPath(p string) string                 { return localpath.ResolveExisting(p, filepath.EvalSymlinks) }
func writeFileAtomic(path string, data []byte) error {
	return localpath.WriteAtomic(path, bytes.NewReader(data))
}

func branchCheckedOutAt(ctx context.Context, dir, branch string) (string, error) {
	return managedworkspace.BranchCheckedOutAt(ctx, dir, branch, Git)
}

type refusalData struct {
	Delivered string  `json:"delivered"`
	Branch    *string `json:"branch,omitempty"`
	Want      string  `json:"want,omitempty"`
	Removed   bool    `json:"removed,omitempty"`
	Error     string  `json:"error,omitempty"`
}

func worktreeRefusal(code, message string, data refusalData) error {
	data.Delivered = "none"
	b, _ := json.Marshal(data)
	return &rpc.Error{Code: code, Message: message, Data: b}
}
