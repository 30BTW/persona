package managedworkspace

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

// workspaceUsageObserver is an optional host extension implemented by the assistant
// Manager so owned linked worktree eligibility can cross-check live/unarchived
// sessions and open to-dos without widening managedworkspace.Host.
type workspaceUsageObserver interface {
	OwnedWorktreeBlocked(ctx context.Context, machine, path, ignoreSession string) string
}

// ReclaimOnArchiveAsync evaluates whether an archived Agent session's Persona-owned
// linked worktree can be safely reclaimed when reclaim_on_archive is enabled.
// It runs asynchronously so archiving never blocks on Git or network checks.
func (c Component) ReclaimOnArchiveAsync(parent context.Context, machine, sessionID, cwd string) {
	cwd = strings.TrimSpace(cwd)
	if machine == "" || cwd == "" {
		return
	}
	_, _, onArchive := c.ReclaimPolicy(parent)
	if !onArchive {
		return
	}
	base := parent
	if base == nil {
		base = context.Background()
	}
	if run := c.host.RunCtx(); run != nil && run.Err() == nil {
		base = run
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(base), 25*time.Second)
		defer cancel()
		if reason, removed := c.ReclaimArchivedSessionWorktree(ctx, machine, sessionID, cwd); removed {
			c.host.Logf("archive worktree reclaim %s/%s (%s): removed", machine, sessionID, cwd)
		} else if reason != "" && reason != "unknown_ownership" && reason != "unsupported" {
			c.host.Logf("archive worktree reclaim %s/%s (%s): kept (%s)", machine, sessionID, cwd, reason)
		}
	}()
}

// ReclaimArchivedSessionWorktree performs a strict safety-checked reclaim for one
// archived Agent session's worktree path. It returns (skipReason, removed).
func (c Component) ReclaimArchivedSessionWorktree(ctx context.Context, machine, sessionID, cwd string) (string, bool) {
	cwd = strings.TrimSpace(cwd)
	if machine == "" || cwd == "" {
		return "invalid_input", false
	}
	_, _, onArchive := c.ReclaimPolicy(ctx)
	if !onArchive {
		return "policy_disabled", false
	}
	if !c.storageNodeReachable(ctx, machine) {
		return "node_unavailable", false
	}
	if reason := c.ownedWorktreeUsageBlock(ctx, machine, cwd, sessionID); reason != "" {
		return reason, false
	}
	var result repositorywire.StorageRemoval
	req := repositorywire.ReclaimOwnedWorktreeRequest{
		Target: repositorywire.StorageTarget{Kind: repositorywire.StorageOwnedWorktree},
		Path:   cwd,
	}
	if err := c.host.Call(ctx, machine, repositorywire.MethodReclaimOwnedWorktree, req, &result); err != nil {
		return storageCallFailure(err), false
	}
	if result.Removed {
		return "", true
	}
	if result.SkipReason != "" {
		return result.SkipReason, false
	}
	return "cleanup_failed", false
}

// ownedWorktreeUsageBlock checks whether any open to-do or unarchived/live session
// (excluding ignoreSession) still references path on machine.
func (c Component) ownedWorktreeUsageBlock(ctx context.Context, machine, path, ignoreSession string) string {
	if obs, ok := c.host.(workspaceUsageObserver); ok {
		if reason := obs.OwnedWorktreeBlocked(ctx, machine, path, ignoreSession); reason != "" {
			return reason
		}
		return ""
	}
	// Fallback when the host does not expose to-do/archive bindings: check live sessions directly.
	sessions, err := c.host.Sessions(ctx, machine)
	if err != nil {
		return ""
	}
	target := cleanSlashPath(path)
	for _, s := range sessions {
		if s.SessionID == ignoreSession || s.Archived || s.Status == proto.StatusOffline {
			continue
		}
		if sameOrChildPath(s.Cwd, target) {
			return "worktree_in_use"
		}
	}
	return ""
}

func cleanSlashPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	return filepath.Clean(p)
}

// PathInsideOrEqual reports whether candidate is equal to or nested inside root.
func PathInsideOrEqual(candidate, root string) bool {
	return sameOrChildPath(candidate, cleanSlashPath(root))
}

func sameOrChildPath(candidate, root string) bool {
	c := cleanSlashPath(candidate)
	if c == "" || root == "" {
		return false
	}
	if c == root {
		return true
	}
	rel, err := filepath.Rel(root, c)
	return err == nil && rel != "." && !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel)
}

// ReclaimOwnedWorktrees sweeps Persona/herdr-owned linked worktrees on reachable
// machines when automatic retention is enabled (not "off") and removes only those
// that pass both Manager occupancy checks and Node Git safety checks.
func (c Component) ReclaimOwnedWorktrees(ctx context.Context, now time.Time) {
	saved, err := c.retentionSetting(ctx, now)
	if err != nil {
		return
	}
	if _, enabled := c.effectiveRetention(ctx, saved).Grace(); !enabled {
		return
	}
	for _, d := range c.host.DeviceList(ctx) {
		if ctx.Err() != nil {
			return
		}
		if !d.Reachable && !d.Online {
			continue
		}
		nodeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		var report proto.MachineGitStorageReport
		err := c.host.Call(nodeCtx, d.ID, proto.MethodMachineGitStorage, struct{}{}, &report)
		cancel()
		if err != nil {
			continue
		}
		for _, item := range report.ManagedWorktrees {
			if ctx.Err() != nil {
				return
			}
			if item.Kind != repositorywire.StorageOwnedWorktree || !item.CanReclaim || item.SkipReason != "" || item.ExpectedVersion == "" {
				continue
			}
			if c.ownedWorktreeUsageBlock(ctx, d.ID, item.Path, "") != "" {
				continue
			}
			callCtx, done := context.WithTimeout(ctx, 25*time.Second)
			var res repositorywire.StorageRemoval
			callErr := c.host.Call(callCtx, d.ID, repositorywire.MethodReclaimOwnedWorktree, repositorywire.ReclaimOwnedWorktreeRequest{
				Target: item.StorageTarget,
				Path:   item.Path,
			}, &res)
			done()
			if callErr == nil && res.Removed {
				c.host.Logf("owned worktree %s on %s: reclaimed", item.Path, d.ID)
			}
		}
	}
}

func isWorktreeResourceKind(kind repositorywire.StorageResourceKind) bool {
	return kind == repositorywire.StorageManagedWorktree ||
		kind == repositorywire.StorageOwnedWorktree ||
		kind == repositorywire.StorageEmptyWorkspace
}

func storageWindowAllowsMerged(closedAt time.Time, window taskworkspace.ReclaimWindow, merges []taskworkspace.MergeProof) bool {
	if !closedAt.After(window.Cutoff) {
		return true
	}
	return window.Setting.ReclaimOnPRMerged && len(merges) > 0 && (window.Now.IsZero() || !closedAt.After(window.Now))
}
