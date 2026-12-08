// Package closedtasks is the hourly housekeeping of closed tasks' checkouts (docs/assistant/todos.md "Stop Agents of
// completed tasks"): a backend workspace goes a week after its task closed, and, with manager.json's
// assistant.closed_worktree_ttl_hours, a task's own worktree (branch task/<to-do id> in a node's checkouts folder) goes
// once its task has been closed that long and nothing in it would be lost, which the node checks right before removing
// it (worktree.reclaim, node/worktree_reclaim.go; #23208).
//
//persona:layer application
package closedtasks

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

// WorkspaceRetention is how long a closed task keeps its backend workspace, so it can be resumed.
const WorkspaceRetention = 7 * 24 * time.Hour

// MaxWorktreeTTLHours bounds assistant.closed_worktree_ttl_hours (a year).
const MaxWorktreeTTLHours = 24 * 365

const (
	methodReclaim    = "worktree.reclaim" // the node's (node/worktree_reclaim.go)
	taskBranchPrefix = "task/"            // a new workspace's own branch: task/<to-do id>
	passEvery        = time.Hour
)

// reclaimTimeout bounds one node's answer: its checks, git worktree remove and prune (a variable: tests).
var reclaimTimeout = 2 * time.Minute

// Host is what the housekeeping needs of the assistant besides platform.Base.
type Host interface {
	platform.Base
	// ManagerIdentity is this manager's identity, which its backend workspaces are recorded under.
	ManagerIdentity() string
	// EachTaskFolder calls fn for every Agent of every to-do: the to-do's id, when it closed (zero while it is open),
	// the Agent's computer (its canonical id) and the folder it works in ("" when unknown). fn must not call back.
	EachTaskFolder(fn func(todo string, closed time.Time, machine, folder string))
	// CleanupBackendWorkspace cleans one backend workspace through assistant/managedworkspace.
	CleanupBackendWorkspace(ctx context.Context, id, op string, force, deleteBranch bool, closedBefore ...time.Time) (*taskworkspace.Record, error)
}

// Run is the housekeeping loop: first after first, then hourly, until ctx ends.
func Run(ctx context.Context, h Host, first time.Duration) {
	timer := time.NewTimer(first)
	defer timer.Stop()
	settled := settledFolders{}
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-timer.C:
			cleanupWorkspaces(ctx, h, now.Add(-WorkspaceRetention))
			reclaimWorktrees(ctx, h, now, settled)
			timer.Reset(passEvery)
		}
	}
}

// cleanupWorkspaces cleans the backend workspaces of tasks closed before cutoff; one a check keeps stays for a later
// pass.
func cleanupWorkspaces(ctx context.Context, h Host, cutoff time.Time) {
	store, ok := h.Store().(interface {
		ExpiredWorkspaceHeads(context.Context, string, time.Time) (map[string]string, error)
	})
	if !ok {
		return
	}
	heads, err := store.ExpiredWorkspaceHeads(ctx, h.ManagerIdentity(), cutoff)
	if err != nil {
		h.Logf("closed workspace lookup: %v", err)
		return
	}
	for todo, op := range heads {
		if ctx.Err() != nil {
			return
		}
		if _, err := h.CleanupBackendWorkspace(ctx, todo, op, false, false, cutoff); err != nil {
			h.Logf("closed workspace %s retained: %v", op, err)
		}
	}
}

// settledFolders: (machine, folder) whose answer will not change while the manager runs (removed, not the task's own
// worktree, a node without the method), so a later pass does not ask again. A refusal that may change (changes,
// unpushed commits, a process inside, the computer unreachable) is asked again next pass.
type settledFolders map[[2]string]bool

// folder is one folder to ask about: an Agent of the closed task todo worked in path on machine.
type folder struct {
	todo, machine, path string
}

// worktreeTTL is assistant.closed_worktree_ttl_hours as a duration; zero is off.
func worktreeTTL(ctx context.Context, h Host) time.Duration {
	hours := h.Hello(ctx).Assistant.ClosedWorktreeTTLHours
	if hours == nil || *hours <= 0 || *hours > MaxWorktreeTTLHours {
		return 0
	}
	return time.Duration(*hours) * time.Hour
}

// closedFolders are the folders of tasks closed at least ttl before now, each once, in a stable order. A folder an
// Agent of an open to-do works in, or under, on the same computer is left out: it may be that to-do's checkout now.
func closedFolders(h Host, now time.Time, ttl time.Duration) []folder {
	inUse := map[string][]string{} // machine → folders of open to-dos' Agents
	var closed []folder
	h.EachTaskFolder(func(todo string, at time.Time, machine, path string) {
		switch {
		case path == "":
		case at.IsZero():
			inUse[machine] = append(inUse[machine], path)
		case now.Sub(at) >= ttl && proto.NodeAbs(path):
			closed = append(closed, folder{todo: todo, machine: machine, path: proto.NodeClean(path)})
		}
	})
	seen := map[[2]string]bool{}
	var out []folder
	for _, f := range closed {
		key := [2]string{f.machine, f.path}
		if seen[key] || slices.ContainsFunc(inUse[f.machine], func(cwd string) bool { return pathWithin(cwd, f.path) }) {
			continue
		}
		seen[key] = true
		out = append(out, f)
	}
	slices.SortFunc(out, func(a, b folder) int {
		return strings.Compare(a.machine+"\x00"+a.path+"\x00"+a.todo, b.machine+"\x00"+b.path+"\x00"+b.todo)
	})
	return out
}

// pathWithin: the node's path p is dir or lies under it, compared as the node's paths are (proto.NodeKey).
func pathWithin(p, dir string) bool {
	p, dir = strings.ReplaceAll(proto.NodeKey(p), `\`, "/"), strings.TrimRight(strings.ReplaceAll(proto.NodeKey(dir), `\`, "/"), "/")
	return dir != "" && (p == dir || strings.HasPrefix(p, dir+"/"))
}

// reclaimWorktrees asks each reachable computer to reclaim its closed tasks' own worktrees (see the package comment).
// settled carries over between passes.
func reclaimWorktrees(ctx context.Context, h Host, now time.Time, settled settledFolders) {
	ttl := worktreeTTL(ctx, h)
	if ttl == 0 {
		return
	}
	folders := closedFolders(h, now, ttl)
	current := map[[2]string]bool{}
	for _, f := range folders {
		current[[2]string{f.machine, f.path}] = true
	}
	for key := range settled { // a folder no longer asked about (its to-do reopened or deleted) is forgotten
		if !current[key] {
			delete(settled, key)
		}
	}
	if len(folders) == 0 {
		return
	}
	reachable := map[string]bool{}
	for _, d := range h.Devices(ctx) {
		reachable[d.ID] = d.Reachable
	}
	for _, f := range folders {
		if ctx.Err() != nil {
			return
		}
		key := [2]string{f.machine, f.path}
		if settled[key] || !reachable[f.machine] {
			continue
		}
		var res proto.WorktreeReclaimed
		callCtx, cancel := context.WithTimeout(ctx, reclaimTimeout)
		err := h.Call(callCtx, f.machine, methodReclaim, map[string]any{"path": f.path, "branch": taskBranchPrefix + f.todo}, &res)
		cancel()
		switch {
		case err == nil && res.Removed:
			settled[key] = true
			h.Logf("task %s: reclaimed its worktree %s/%s (closed over %s ago, branch %s%s kept)", f.todo, f.machine, f.path, ttl, taskBranchPrefix, f.todo)
		case err == nil:
			h.Logf("task %s: worktree %s/%s kept: the node removed nothing", f.todo, f.machine, f.path)
		case final(err):
			settled[key] = true
			h.Logf("task %s: worktree %s/%s left alone: %v", f.todo, f.machine, f.path, err)
		default:
			h.Logf("task %s: worktree %s/%s kept for now: %v", f.todo, f.machine, f.path, err)
		}
	}
}

// final: the node's answer will not change for this folder: not the task's own worktree, or a node without
// worktree.reclaim.
func final(err error) bool {
	var re *rpc.Error
	if errors.As(err, &re) && (re.Code == "not_our_worktree" || re.Code == "reclaim_branch") {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unknown method "+methodReclaim) || strings.Contains(msg, "method not found")
}
