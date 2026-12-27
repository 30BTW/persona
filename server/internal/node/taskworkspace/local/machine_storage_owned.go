package local

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/node/taskworkspace/local/managedworkspace"
	"github.com/nwverse/persona/server/internal/proto"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

const ownedWorktreeRemoteTimeout = 12 * time.Second

// ownedWorktreeRoots returns the deduplicated host worktree roots whose two-level
// layout (<root>/<repo>/<checkout>) holds Persona/herdr-managed linked worktrees.
func (n *Service) ownedWorktreeRoots() []string {
	if n.home == "" {
		return nil
	}
	candidates := []string{
		herdr.WorktreesDir(n.home),
		filepath.Join(n.home, ".herdr", "worktrees"),
	}
	var out []string
	seen := map[string]bool{}
	for _, raw := range candidates {
		dir := proto.ExpandHome(strings.TrimSpace(raw), n.home)
		if dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		dir = filepath.Clean(dir)
		key := realPath(dir)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, dir)
	}
	return out
}

func (n *Service) isOwnedWorktreePath(path string) bool {
	if path == "" || !filepath.IsAbs(path) {
		return false
	}
	physical := realPath(filepath.Clean(path))
	for _, root := range n.ownedWorktreeRoots() {
		realRoot := realPath(root)
		rel, err := filepath.Rel(realRoot, physical)
		if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
			continue
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		// <root>/<repo>/<checkout> (and never <root>/<repo> itself).
		if len(parts) == 2 && parts[0] != "" && parts[1] != "" && parts[0] != "." && parts[1] != "." && !strings.HasPrefix(parts[0], ".") && !strings.HasPrefix(parts[1], ".") {
			return true
		}
	}
	return false
}

// inventoryOwnedWorktrees discovers Persona/herdr-owned linked worktrees under
// the configured host worktrees roots that are not already tracked by a Manager receipt.
func (n *Service) inventoryOwnedWorktrees(ctx context.Context, report *proto.MachineGitStorageReport, knownPaths map[string]bool) {
	if n.home == "" {
		return
	}
	for _, root := range n.ownedWorktreeRoots() {
		if ctx.Err() != nil {
			report.Partial = true
			return
		}
		if _, err := os.Lstat(root); err != nil {
			continue
		}
		repos, partial := storageDirEntries(root, storageDirectoryCap)
		report.Partial = report.Partial || partial
		for _, repoEntry := range repos {
			if ctx.Err() != nil || len(report.ManagedWorktrees) >= proto.StorageInventoryLimit {
				report.Partial = true
				return
			}
			if !repoEntry.IsDir() || strings.HasPrefix(repoEntry.Name(), ".") {
				continue
			}
			repoDir := filepath.Join(root, repoEntry.Name())
			checkouts, cPartial := storageDirEntries(repoDir, storageDirectoryCap)
			report.Partial = report.Partial || cPartial
			for _, checkoutEntry := range checkouts {
				if ctx.Err() != nil || len(report.ManagedWorktrees) >= proto.StorageInventoryLimit {
					report.Partial = true
					return
				}
				if !checkoutEntry.IsDir() || strings.HasPrefix(checkoutEntry.Name(), ".") {
					continue
				}
				candidate := filepath.Join(repoDir, checkoutEntry.Name())
				physical := realPath(candidate)
				if knownPaths[physical] {
					continue
				}
				// Linked worktrees have a regular .git file (never a directory).
				dotGit, err := os.Lstat(filepath.Join(candidate, ".git"))
				if err != nil || !dotGit.Mode().IsRegular() {
					continue
				}
				knownPaths[physical] = true
				item := n.inspectOwnedWorktree(ctx, candidate, repoEntry.Name(), true)
				report.CheckoutBytes += item.EstimatedBytes
				report.Partial = report.Partial || item.SizePartial
				report.ManagedWorktrees = append(report.ManagedWorktrees, item)
			}
		}
	}
}

func (n *Service) inspectOwnedWorktree(ctx context.Context, path, repoHint string, measureSize bool) repository.StorageResource {
	physical := realPath(filepath.Clean(path))
	item := repository.StorageResource{
		StorageTarget: repository.StorageTarget{
			ResourceID: storageResourceID(repository.StorageOwnedWorktree, physical),
			Kind:       repository.StorageOwnedWorktree,
			RepoID:     repository.RepositoryID(repoHint),
		},
		Path: path,
	}
	if measureSize {
		item.EstimatedBytes, item.SizePartial = StorageSize(ctx, path)
	}
	if ctx.Err() != nil {
		item.SkipReason = "scan_budget"
		return item
	}
	if !n.SafeWorkspaceReclaim() {
		item.SkipReason = "unsupported"
		return item
	}
	if err := n.GuardBackendDeletion(path); err != nil {
		item.SkipReason = "unknown_ownership"
		return item
	}
	if !n.isOwnedWorktreePath(path) || managedworkspace.NoLinks(path) != nil {
		item.SkipReason = "unknown_ownership"
		return item
	}
	st, err := n.host.LocalStatus(ctx, path)
	if err != nil {
		item.SkipReason = "inspection_failed"
		return item
	}
	if !st.Worktree || !st.Ours || st.Root == "" || realPath(st.Path) != physical {
		item.SkipReason = "unknown_ownership"
		return item
	}
	common, err := AbsGit(ctx, st.Path, "--git-common-dir")
	if err != nil {
		item.SkipReason = "inspection_failed"
		return item
	}
	if code := managedworkspace.CheckRegistration(ctx, st.Path, common, false); code != "" {
		item.SkipReason = code
		return item
	}
	if code := n.ownedWorktreeOccupant(ctx, st.Path); code != "" {
		item.SkipReason = storageReclaimReason(code)
		return item
	}
	if code, _ := managedworkspace.CheckReclaim(ctx, st.Path, common); code != "" {
		item.SkipReason = storageReclaimReason(code)
		return item
	}
	head, err := managedworkspace.ReadGit(ctx, st.Path, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil || !repository.FullOID(head) {
		item.SkipReason = "inspection_failed"
		return item
	}
	item.ExpectedHead = repository.CommitOID(head)
	if code := n.verifyOwnedWorktreeUpstream(ctx, common, head, st.Branch); code != "" {
		item.SkipReason = storageReclaimReason(code)
		return item
	}
	admin, err := managedworkspace.ReadGit(ctx, st.Path, "rev-parse", "--absolute-git-dir")
	if err != nil {
		item.SkipReason = "inspection_failed"
		return item
	}
	admin = managedworkspace.GitPath(admin)
	physID := storagePhysicalIdentity(st.Path)
	adminID := storagePhysicalIdentity(admin)
	if physID == "" || adminID == "" {
		item.SkipReason = "identity_mismatch"
		return item
	}
	item.PhysicalIdentity = physID
	item.ExpectedVersion = taskworkspace.Hash([]any{common, adminID, st.Branch, head})
	item.CanReclaim = true
	return item
}

func (n *Service) ownedWorktreeOccupant(ctx context.Context, path string) string {
	if n.agentRunsIn(path) {
		return "worktree_in_use"
	}
	if n.host.WorkspaceTerminalIn(path) {
		return "worktree_terminal_open"
	}
	if busy, err := n.host.ProcessBusy(ctx, path); err != nil {
		return "worktree_process_unobservable"
	} else if busy {
		return "worktree_busy_process"
	}
	return ""
}

func (n *Service) verifyOwnedWorktreeUpstream(ctx context.Context, common, head, branch string) string {
	originURL, err := managedworkspace.ReadGit(ctx, common, "remote", "get-url", "--all", "origin")
	if err != nil || strings.TrimSpace(originURL) == "" {
		return "upstream_unverified"
	}
	listing, err := n.state.remoteFetches.run(ctx, strings.TrimSpace(originURL), func(ctx context.Context) (string, error) {
		return GitTimed(ctx, common, ownedWorktreeRemoteTimeout, "ls-remote", "--symref", "--", "origin", "HEAD", "refs/heads/*")
	})
	if err != nil {
		if ctx.Err() != nil {
			return "scan_budget"
		}
		return "upstream_unavailable"
	}
	var branches []string
	if branch != "" {
		branches = []string{"refs/heads/" + branch}
	}
	return managedworkspace.VerifyUpstreamHead(ctx, common, head, listing, nil, branches...)
}

// ReclaimOwnedWorktree safely removes a Persona/herdr-owned linked worktree after
// re-verifying every ownership, Git safety, upstream head, and occupancy guard.
// When target.ExpectedVersion is populated (preview/confirm path), the physical
// identity, head, and version must match verbatim before removal.
func (n *Service) ReclaimOwnedWorktree(ctx context.Context, req repository.ReclaimOwnedWorktreeRequest) (repository.StorageRemoval, error) {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	path := proto.ExpandHome(strings.TrimSpace(req.Path), n.home)
	res := repository.StorageRemoval{
		ResourceID: req.Target.ResourceID,
		Kind:       repository.StorageOwnedWorktree,
	}
	if path == "" || !filepath.IsAbs(path) {
		res.SkipReason = "invalid_input"
		return res, nil
	}
	physical := realPath(filepath.Clean(path))
	expectedID := storageResourceID(repository.StorageOwnedWorktree, physical)
	if req.Target.ResourceID != "" && (req.Target.Kind != repository.StorageOwnedWorktree || req.Target.ResourceID != expectedID) {
		res.SkipReason = "invalid_input"
		return res, nil
	}
	if res.ResourceID == "" {
		res.ResourceID = expectedID
	}
	repoHint := string(req.Target.RepoID)
	if repoHint == "" {
		repoHint = filepath.Base(filepath.Dir(physical))
	}
	inspected := n.inspectOwnedWorktree(ctx, path, repoHint, false)
	if inspected.SkipReason != "" {
		res.SkipReason = inspected.SkipReason
		return res, nil
	}
	if req.Target.ExpectedVersion != "" {
		if inspected.PhysicalIdentity != req.Target.PhysicalIdentity ||
			inspected.ExpectedHead != req.Target.ExpectedHead ||
			inspected.ExpectedVersion != req.Target.ExpectedVersion {
			res.SkipReason = "resource_changed"
			return res, nil
		}
	}
	// Recheck live occupancy immediately before removal.
	if code := n.ownedWorktreeOccupant(ctx, inspected.Path); code != "" {
		res.SkipReason = storageReclaimReason(code)
		return res, nil
	}
	parentDir := filepath.Dir(inspected.Path)
	before, measured := workspaceFreeBytes(parentDir)
	removed, err := n.host.RemoveWorktree(ctx, inspected.Path)
	if err != nil || !removed.Removed {
		res.SkipReason = "cleanup_failed"
		return res, nil
	}
	res.Removed = true
	res.FreedBytes = storageFreedBytes(parentDir, before, measured)
	// Clean up empty parent repo directory only if it has no remaining entries.
	if entries, err := os.ReadDir(parentDir); err == nil && len(entries) == 0 && slices.ContainsFunc(n.ownedWorktreeRoots(), func(root string) bool {
		return realPath(filepath.Dir(parentDir)) == realPath(root)
	}) {
		_ = os.Remove(parentDir)
	}
	return res, nil
}
