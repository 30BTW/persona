package node

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"github.com/nwverse/persona/server/internal/node/managedworkspace"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

func (n *Node) safeWorkspaceReclaim() bool {
	return n.sessionScope == nil && (runtime.GOOS == "linux" || runtime.GOOS == "darwin")
}

func (e *workspaceExecutor) reclaim(ctx context.Context, req taskworkspace.ReclaimRequest) (taskworkspace.Record, error) {
	j := &e.journal
	if req.Attempt > j.ReclaimAttempt {
		switch {
		case j.State == "removed":
			j.ReclaimError = nil
		case req.Abort:
			j.ReclaimError = e.reclaimProblem("reclaim_cancelled", "", j.Plan.RootPath)
		default:
			j.ReclaimError = e.reclaimCheckouts(ctx, req.Merges)
		}
		if !j.InFlight {
			j.ReclaimAttempt = req.Attempt
		}
		if err := e.save(); err != nil {
			return taskworkspace.Record{}, err
		}
	}
	result := j.Record
	result.Error = j.ReclaimError
	return result, nil
}

func (e *workspaceExecutor) reclaimProblem(code, repo, path string) *taskworkspace.Problem {
	return taskworkspace.Failure(code, taskworkspace.ReclaimMethod, e.journal.OperationID, repo, path)
}

// The workspace and root locks are already held. Keep every shared-store
// lock through preflight and removal, in a stable order across containers.
func (e *workspaceExecutor) reclaimCheckouts(ctx context.Context, merges []taskworkspace.MergeProof) *taskworkspace.Problem {
	j := &e.journal
	root := j.Plan.RootPath
	if len(j.Uses) != 0 || j.Launch != nil {
		return e.reclaimProblem("worktree_in_use", "", root)
	}
	var stores []string
	for _, r := range j.Repositories {
		if r.WorkspaceOrigin() == repository.WorkspaceOriginSharedStore {
			stores = append(stores, r.RepoID)
		}
	}
	slices.Sort(stores)
	for _, repo := range slices.Compact(stores) {
		lock, err := e.n.lockRepository(ctx, repo)
		if err != nil {
			return e.reclaimProblem("operation_busy", repo, root)
		}
		e.locks = append(e.locks, lock)
	}
	if err := taskworkspace.ValidateCleanup(j.Record); err != nil {
		return e.reclaimProblem("identity_mismatch", "", root)
	}
	_, rootErr := os.Lstat(root)
	missingRoot := errors.Is(rootErr, os.ErrNotExist) && j.Cleanup != nil
	if !missingRoot {
		if code := e.ownershipProblem(root); code != "" {
			return e.reclaimProblem(code, "", root)
		}
	}
	if problem := e.inspectWorkspaceOccupancy(ctx); problem != nil {
		return e.reclaimProblem(problem.Code, "", root)
	}
	for i := range j.Repositories {
		r := &j.Repositories[i]
		if !e.sameGitDir(r) || r.WorkspaceOrigin() == repository.WorkspaceOriginBorrowedLocal {
			return e.reclaimProblem("identity_mismatch", r.RepoID, r.Path)
		}
		if j.Cleanup != nil && !r.Removed {
			if _, err := os.Lstat(r.Path); errors.Is(err, os.ErrNotExist) {
				fields, err := managedworkspace.WorktreeList(ctx, r.CommonDir)
				if err == nil && !managedworkspace.Listed(fields, r.Path) {
					r.Removed = true // removal finished before its progress write
					j.Cleanup.ReleasedBytes = nil
				}
			}
		}
		if r.Removed {
			if _, err := os.Lstat(r.Path); !errors.Is(err, os.ErrNotExist) {
				return e.reclaimProblem("identity_mismatch", r.RepoID, r.Path)
			}
			continue
		}
		if code := e.checkReclaimCheckout(ctx, r); code != "" {
			return e.reclaimProblem(code, r.RepoID, r.Path)
		}
		if code := e.proveReclaimHead(ctx, r, merges); code != "" {
			return e.reclaimProblem(code, r.RepoID, r.Path)
		}
	}
	if !missingRoot {
		if problem := e.inspectWorkspaceContainer(); problem != nil {
			return e.reclaimProblem(problem.Code, "", root)
		}
	}
	if e.n.agentRunsIn(root) {
		return e.reclaimProblem("worktree_in_use", "", root)
	}
	if e.n.workspaceTerminalIn(root) {
		return e.reclaimProblem("worktree_terminal_open", "", root)
	}
	if busy, err := processCwdsIn(ctx, root); err != nil {
		return e.reclaimProblem("worktree_process_unobservable", "", root)
	} else if busy {
		return e.reclaimProblem("worktree_busy_process", "", root)
	}
	if j.Cleanup == nil {
		j.Cleanup = &taskworkspace.CleanupResult{RetainedPaths: []string{}, ReleasedBytes: new(int64)}
	}
	for i := range j.Repositories {
		r := &j.Repositories[i]
		if !slices.Contains(j.Cleanup.RetainedPaths, r.CommonDir) {
			j.Cleanup.RetainedPaths = append(j.Cleanup.RetainedPaths, r.CommonDir)
		}
		if r.Removed {
			continue
		}
		// A network check or removal of a sibling may have taken time. Git's
		// own final check will also refuse a dirty or locked worktree.
		head := r.CurrentHead
		if code := e.checkReclaimCheckout(ctx, r); code != "" {
			return e.reclaimProblem(code, r.RepoID, r.Path)
		}
		if r.CurrentHead != head {
			return e.reclaimProblem("workspace_drift", r.RepoID, r.Path)
		}
		measure := measureWorkspaceRemoval(r.Path, j.Cleanup)
		if !managedworkspace.RemoveCheckout(ctx, r.CommonDir, r.Path, false, e.git) {
			return e.reclaimProblem("cleanup_failed", r.RepoID, r.Path)
		}
		measure()
		r.Removed = true
		if err := e.save(); err != nil {
			return e.reclaimProblem("persistence_failed", r.RepoID, r.Path)
		}
	}
	if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
		if !e.owned(root) {
			return e.reclaimProblem("identity_mismatch", "", root)
		}
		measure := measureWorkspaceRemoval(root, j.Cleanup)
		if err := syscall.Rmdir(root); err != nil {
			return e.reclaimProblem("cleanup_retained", "", root)
		}
		measure()
	}
	j.State, j.Cleanup.Removed = "removed", true
	return nil
}

func (n *Node) workspaceTerminalIn(root string) bool {
	root = realPath(root)
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, layout := range n.layouts {
		for _, pane := range layout.panes {
			if pane.PaneID != "" && (pane.Cwd != "" && within(realPath(pane.Cwd), root) ||
				pane.ForegroundCwd != "" && within(realPath(pane.ForegroundCwd), root)) {
				return true
			}
		}
	}
	return false
}

func (e *workspaceExecutor) checkReclaimCheckout(ctx context.Context, r *taskworkspace.Instance) string {
	if code := e.inspectCheckout(ctx, r); code != "" {
		return code
	}
	code := managedworkspace.ReclaimProblem(ctx, r.Path, r.CommonDir)
	if code == "" {
		r.Dirty, r.Error = false, nil
	}
	return code
}

func (e *workspaceExecutor) proveReclaimHead(ctx context.Context, r *taskworkspace.Instance, merges []taskworkspace.MergeProof) string {
	identity := r.Input.SourceSnapshot.Identity
	for _, proof := range merges {
		if proof.Valid() && proof.Repository == identity && string(proof.HeadOID) == r.CurrentHead {
			return ""
		}
	}
	// A local checkout without a frozen remote identity cannot use an
	// arbitrary origin configured after the workspace was prepared.
	upstream := r.Input.SourceSnapshot.CloneURL
	actual, err := managedworkspace.ReadGit(ctx, r.CommonDir, "remote", "get-url", "--all", "origin")
	if err != nil || upstream == "" || actual != upstream {
		return "upstream_unverified"
	}
	listing, err := e.sourceGit(ctx, upstream, taskworkspace.GitTimeout, r.CommonDir, "ls-remote", "--symref", "--", "origin", "HEAD", "refs/heads/*")
	if err != nil {
		return "upstream_unavailable"
	}
	branches := []string{r.ResolvedRef, "refs/heads/" + r.CurrentBranch}
	if upstreamRef, err := managedworkspace.ReadGit(ctx, r.Path, "rev-parse", "--symbolic-full-name", "@{upstream}"); err == nil {
		if branch, ok := strings.CutPrefix(upstreamRef, "refs/remotes/origin/"); ok {
			branches = append(branches, "refs/heads/"+branch)
		}
	}
	return managedworkspace.VerifyUpstreamHead(ctx, r.CommonDir, r.CurrentHead, listing,
		func(args ...string) (string, error) {
			return e.sourceGit(ctx, upstream, taskworkspace.GitTimeout, r.CommonDir, args...)
		}, branches...)
}

// Account for filesystem blocks observed to become free across a successful
// removal. This is a net measurement, including concurrent filesystem activity.
func measureWorkspaceRemoval(path string, cleanup *taskworkspace.CleanupResult) func() {
	parent := filepath.Dir(path)
	before, ok := workspaceFreeBytes(parent)
	return func() {
		after, measured := workspaceFreeBytes(parent)
		if !ok || !measured {
			cleanup.ReleasedBytes = nil
		} else if cleanup.ReleasedBytes != nil {
			*cleanup.ReleasedBytes += max(0, after-before)
		}
	}
}
