package node

// Reclaiming a closed task's own worktree (#23208, docs/assistant/todos.md "Stop Agents of completed tasks"): a task with a
// new workspace gets a checkout of its own (branch task/<to-do id>) in the node's checkouts folder, and nothing removed
// it once the task closed, so frequent dispatching filled the disk. When the owner turns on
// manager.json's assistant.closed_worktree_ttl_hours, the manager asks for each such folder of a task closed for longer
// than that, and the node removes it only when nothing in it would be lost, checked here, on the node, right before:
//
//   - the folder is the top of a linked worktree Persona made (worktree.status's Ours), on the branch the manager named,
//     which is a task's own (task/…);
//   - git status is empty: nothing modified, staged or untracked (ignored files, such as cloned caches, don't count);
//     no merge, rebase, cherry-pick, revert or bisect is under way; the worktree is not locked;
//   - every commit of HEAD is on a remote-tracking branch (a repository without remotes keeps its worktrees);
//   - no Agent runs in it and no process has its working directory in it (a terminal the user left there counts).
//
// Then the existing worktree.remove (no force; the branch stays) and git worktree prune. Any check that cannot be
// made is a refusal: the worktree stays.

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// taskBranchPrefix is the branch prefix of a task's own worktree (the manager's "task/<to-do id>").
const taskBranchPrefix = "task/"

// The refusals of worktree.reclaim; not_our_worktree and reclaim_branch never change for the folder, the others may.
const (
	reclaimNotOurs     = "not_our_worktree"
	reclaimBranch      = "reclaim_branch"
	reclaimDirty       = "reclaim_dirty"
	reclaimOperation   = "reclaim_operation"
	reclaimLocked      = "reclaim_locked"
	reclaimUnpushed    = "reclaim_unpushed"
	reclaimInUse       = "reclaim_in_use"
	reclaimBusyProcess = "reclaim_busy_process"
	reclaimFailed      = "reclaim_failed"
)

func init() { nodeRPC("worktree.reclaim", (*Node).worktreeReclaimRPC) } // the manager's, for a closed task's own worktree

// worktreeReclaimParams is worktree.reclaim's request: the worktree's folder and the branch it must be on.
type worktreeReclaimParams struct {
	Path   string `json:"path"`
	Branch string `json:"branch"`
}

func (n *Node) worktreeReclaimRPC(ctx context.Context, p worktreeReclaimParams) (proto.WorktreeReclaimed, error) {
	return n.worktreeReclaim(ctx, p.Path, p.Branch)
}

// processCwdsIn reports whether a process other than the node has its working directory at dir or inside it. An
// error means the node could not tell, which counts as busy. A variable: tests replace it.
var processCwdsIn = processCwdInside

// gitOperationFiles are the files git keeps in a worktree's git directory while an operation is under way.
var gitOperationFiles = []string{"MERGE_HEAD", "rebase-merge", "rebase-apply", "CHERRY_PICK_HEAD", "REVERT_HEAD", "BISECT_LOG"}

// worktreeReclaim removes the closed task's worktree at path when nothing would be lost (see the top of this file).
func (n *Node) worktreeReclaim(ctx context.Context, path, branch string) (proto.WorktreeReclaimed, error) {
	res, err := n.reclaimWorktree(ctx, path, branch)
	if err != nil {
		n.logf("worktree %s: kept, not reclaimed: %v", path, err)
	} else {
		n.logf("worktree %s: reclaimed for its closed task (branch %s kept)", res.Path, res.Branch)
	}
	return res, err
}

func (n *Node) reclaimWorktree(ctx context.Context, path, branch string) (proto.WorktreeReclaimed, error) {
	var res proto.WorktreeReclaimed
	p := proto.ExpandHome(strings.TrimSpace(path), n.home)
	branch = strings.TrimSpace(branch)
	if p == "" || !filepath.IsAbs(p) {
		return res, refusal(reclaimNotOurs, "this folder is not a worktree Persona made", nil)
	}
	if err := n.guardBackendDeletion(p); err != nil {
		return res, err
	}
	if !strings.HasPrefix(branch, taskBranchPrefix) || len(branch) == len(taskBranchPrefix) {
		return res, refusal(reclaimBranch, "only a task's own branch (task/…) is reclaimed", map[string]any{"branch": branch})
	}
	st, err := n.worktreeStatusOn(ctx, "", p, nil, false)
	if err != nil {
		return res, refusal(reclaimFailed, err.Error(), nil)
	}
	if !st.Worktree || !st.Ours || st.Root == "" || realPath(filepath.Clean(p)) != realPath(st.Path) {
		return res, refusal(reclaimNotOurs, "this folder is not a worktree Persona made", nil)
	}
	if st.Branch != branch {
		return res, refusal(reclaimBranch, "the worktree is on another branch", map[string]any{"branch": st.Branch, "want": branch})
	}
	res.Path, res.Branch = st.Path, st.Branch
	// Everything, untracked files included, whatever the user's status.showUntrackedFiles says.
	out, err := git(ctx, st.Path, "status", "--porcelain", "--untracked-files=all", "--ignore-submodules=none")
	if err != nil {
		return res, refusal(reclaimFailed, gitFailure(err), nil)
	}
	if strings.TrimSpace(out) != "" {
		return res, refusal(reclaimDirty, "the worktree has changes or untracked files", map[string]any{"dirty": len(strings.Split(strings.TrimSpace(out), "\n"))})
	}
	gitDir, err := absGit(ctx, st.Path, "--git-dir")
	if err != nil {
		return res, refusal(reclaimFailed, gitFailure(err), nil)
	}
	for _, name := range gitOperationFiles {
		if _, err := os.Lstat(filepath.Join(gitDir, name)); err == nil {
			return res, refusal(reclaimOperation, "a git operation is under way in the worktree", map[string]any{"operation": name})
		} else if !errors.Is(err, os.ErrNotExist) {
			return res, refusal(reclaimFailed, err.Error(), nil)
		}
	}
	locked, err := worktreeLocked(ctx, st.Path)
	if err != nil {
		return res, refusal(reclaimFailed, gitFailure(err), nil)
	}
	if locked {
		return res, refusal(reclaimLocked, "the worktree is locked", nil)
	}
	unpushed, err := unpushedCommits(ctx, st.Path)
	if err != nil {
		return res, refusal(reclaimFailed, gitFailure(err), nil)
	}
	if unpushed > 0 {
		return res, refusal(reclaimUnpushed, "the worktree has commits that are on no remote", map[string]any{"unpushed": unpushed})
	}
	if n.agentRunsIn(st.Path) {
		return res, refusal(reclaimInUse, "an agent still runs in this worktree", nil)
	}
	if busy, err := processCwdsIn(ctx, st.Path); err != nil || busy {
		data := map[string]any{}
		if err != nil {
			data["error"] = err.Error()
		}
		return res, refusal(reclaimBusyProcess, "a process still works in this worktree, or the node could not tell", data)
	}
	removed, err := n.worktreeRemove(ctx, "", st.Path, false, false)
	if err != nil {
		return res, err
	}
	if !removed.Removed {
		return res, refusal(reclaimFailed, "the worktree was not removed", nil)
	}
	res.Removed = true
	if _, err := git(ctx, st.Root, "worktree", "prune"); err != nil {
		n.logf("worktree %s: removed, but git worktree prune failed: %s", st.Path, gitFailure(err))
	}
	return res, nil
}

// worktreeLocked: git lists the worktree at path as locked.
func worktreeLocked(ctx context.Context, path string) (bool, error) {
	out, err := git(ctx, path, "worktree", "list", "--porcelain")
	if err != nil {
		return false, err
	}
	want := realPath(filepath.Clean(path))
	current := ""
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if p, ok := strings.CutPrefix(line, "worktree "); ok {
			current = realPath(filepath.Clean(filepath.FromSlash(strings.TrimSpace(p))))
			continue
		}
		if current == want && (line == "locked" || strings.HasPrefix(line, "locked ")) {
			return true, nil
		}
	}
	return false, nil
}

// unpushedCommits counts HEAD's commits that are on no remote-tracking branch. Without any remote, every commit counts.
func unpushedCommits(ctx context.Context, dir string) (int, error) {
	out, err := git(ctx, dir, "rev-list", "--count", "HEAD", "--not", "--remotes")
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(out))
}

// processCwdInside: some process other than this one has its working directory at dir or under it. macOS asks lsof,
// Linux reads /proc; elsewhere the node cannot tell, an error.
func processCwdInside(ctx context.Context, dir string) (bool, error) {
	d := realPath(filepath.Clean(dir))
	var cwds []string
	var err error
	switch runtime.GOOS {
	case "darwin":
		cwds, err = lsofCwds(ctx)
	case "linux":
		cwds, err = procCwds()
	default:
		return false, errors.New("no process listing on " + runtime.GOOS)
	}
	if err != nil {
		return false, err
	}
	for _, cwd := range cwds {
		if within(realPath(filepath.Clean(cwd)), d) {
			return true, nil
		}
	}
	return false, nil
}

// lsofCwds are the working directories lsof lists, but this process's. lsof exits 1 over processes it may not read;
// a listing with entries still counts, an empty one is an error.
func lsofCwds(ctx context.Context) ([]string, error) {
	cmd := exec.CommandContext(ctx, "lsof", "-n", "-w", "-a", "-d", "cwd", "-Fpn")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	runErr := cmd.Run()
	cwds := parseLsofCwds(out.Bytes(), os.Getpid())
	if len(cwds) == 0 {
		if runErr == nil {
			runErr = errors.New("lsof listed no working directories")
		}
		return nil, runErr
	}
	return cwds, nil
}

// parseLsofCwds reads lsof -Fpn output: p<pid> then n<path> lines; self's are left out.
func parseLsofCwds(out []byte, self int) []string {
	var cwds []string
	pid := 0
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "p"):
			pid, _ = strconv.Atoi(line[1:])
		case strings.HasPrefix(line, "n") && pid != self && len(line) > 1:
			cwds = append(cwds, line[1:])
		}
	}
	return cwds
}

// procCwds are the working directories of the processes /proc shows, but this process's; one the node may not read
// (another user's, or gone meanwhile) is left out.
func procCwds() ([]string, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	self := strconv.Itoa(os.Getpid())
	var cwds []string
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil || e.Name() == self {
			continue
		}
		if cwd, err := os.Readlink(filepath.Join("/proc", e.Name(), "cwd")); err == nil {
			cwds = append(cwds, cwd)
		}
	}
	return cwds, nil
}
