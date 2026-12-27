package managedworkspace

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

// CheckSessionOccupancy returns "occupancy_unverified" on lookup errors or incomplete
// inventories and "worktree_in_use" if any other live or unarchived session references path.
func CheckSessionOccupancy(sessions []proto.Session, complete bool, err error, path, ignoreSession string) string {
	if err != nil || !complete {
		return "occupancy_unverified"
	}
	for _, s := range sessions {
		sid := archiveread.SessionIDOf(s)
		if s.SessionID == ignoreSession || sid == ignoreSession {
			continue
		}
		if s.Archived && s.Status == proto.StatusOffline {
			continue
		}
		if PathInsideOrEqual(s.Cwd, path) {
			return "worktree_in_use"
		}
	}
	return ""
}

// workspaceUsageObserver is an optional host extension implemented by the assistant
// Manager so owned linked worktree eligibility can cross-check live/unarchived
// sessions and open to-dos without widening managedworkspace.Host.
type workspaceUsageObserver interface {
	OwnedWorktreeBlocked(ctx context.Context, machine, path, ignoreSession string) string
}

// workspaceCompleteSessionsObserver is an optional host extension that exposes
// session list completeness so automatic owned-worktree sweeps can verify archived
// session timestamps and fail closed when a machine's inventory is incomplete.
type workspaceCompleteSessionsObserver interface {
	CompleteSessions(ctx context.Context, machine string) ([]proto.Session, bool, error)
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
// (excluding ignoreSession) still references path on machine. Unknown or incomplete
// occupancy data always fails closed.
func (c Component) ownedWorktreeUsageBlock(ctx context.Context, machine, path, ignoreSession string) string {
	if strings.TrimSpace(path) == "" {
		return "invalid_input"
	}
	if obs, ok := c.host.(workspaceUsageObserver); ok {
		if reason := obs.OwnedWorktreeBlocked(ctx, machine, path, ignoreSession); reason != "" {
			return reason
		}
		return ""
	}
	// Fallback when the host does not expose full to-do/archive bindings: check sessions
	// and fail closed on lookup error or incomplete inventory.
	sessions, complete, err := c.readCompleteSessions(ctx, machine)
	return CheckSessionOccupancy(sessions, complete, err, path, ignoreSession)
}

func (c Component) readCompleteSessions(ctx context.Context, machine string) ([]proto.Session, bool, error) {
	if obs, ok := c.host.(workspaceCompleteSessionsObserver); ok {
		return obs.CompleteSessions(ctx, machine)
	}
	list, err := c.host.Sessions(ctx, machine)
	return list, err == nil, err
}

// PathInsideOrEqual reports whether candidate equals root or lies nested inside it,
// using platform-independent node path semantics (POSIX slashes and Windows drive/case rules).
func PathInsideOrEqual(candidate, root string) bool {
	c := strings.TrimSpace(candidate)
	r := strings.TrimSpace(root)
	if c == "" || r == "" {
		return false
	}
	return spacework.PathWithin(c, r)
}

// archivedSessionTimeForWorktree returns the most recent archived timestamp among
// offline archived sessions pointing into path on machine. ok is false when no
// archived session attributes the worktree (or when an unarchived/live session still
// references it, which is also rejected by ownedWorktreeUsageBlock).
func archivedSessionTimeForWorktree(sessions []proto.Session, path string) (time.Time, bool) {
	var latest time.Time
	var found bool
	for _, s := range sessions {
		if !PathInsideOrEqual(s.Cwd, path) {
			continue
		}
		if !s.Archived || s.Status != proto.StatusOffline {
			return time.Time{}, false
		}
		var at time.Time
		if s.ArchiveChangedAt != nil && !s.ArchiveChangedAt.IsZero() {
			at = *s.ArchiveChangedAt
		} else if !s.UpdatedAt.IsZero() {
			at = s.UpdatedAt
		}
		if at.IsZero() {
			return time.Time{}, false
		}
		if !found || at.After(latest) {
			latest = at
			found = true
		}
	}
	return latest, found
}

// ReclaimOwnedWorktrees sweeps Persona/herdr-owned linked worktrees on reachable
// machines only when BOTH automatic retention is enabled (not "off") AND the
// reclaim_on_archive lifecycle switch is enabled. Each candidate must:
//   - pass fail-closed Manager occupancy checks (no open to-do, no unarchived/live
//     session, complete to-do and session inventories),
//   - be attributable to an offline archived session whose archive timestamp falls
//     within the configured reclaim window (respecting Since and grace Cutoff), and
//   - pass every Node-side ownership, Git safety, upstream-head, and process check.
func (c Component) ReclaimOwnedWorktrees(ctx context.Context, now time.Time) {
	saved, err := c.retentionSetting(ctx, now)
	if err != nil {
		return
	}
	if !saved.ReclaimOnArchive || saved.Since.IsZero() {
		return
	}
	grace, enabled := c.effectiveRetention(ctx, saved).Grace()
	if !enabled {
		return
	}
	window := taskworkspace.ReclaimWindow{
		Setting: saved,
		Cutoff:  now.Add(-grace),
		Now:     now,
	}
	for _, d := range c.host.DeviceList(ctx) {
		if ctx.Err() != nil {
			return
		}
		if !d.Reachable && !d.Online {
			continue
		}
		sessions, complete, sErr := c.readCompleteSessions(ctx, d.ID)
		if sErr != nil || !complete {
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
			archivedAt, attributed := archivedSessionTimeForWorktree(sessions, item.Path)
			if !attributed || !window.Includes(archivedAt) {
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
