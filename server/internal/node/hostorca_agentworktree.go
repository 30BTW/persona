package node

// A new Agent's own worktree on Orca (#6115, #17050; docs/integrations/terminal.md "A new agent in a worktree"): Orca
// makes it, as a child of the Orca worktree the Agent's folder is (worktree.create with parentWorktree), so Orca's
// sidebar lists it under that one and the Agent's start opens in it by its id; and Orca takes it away again
// (worktree.rm), so its sidebar learns it is gone and its archive hooks run. A plain `git worktree add` in Orca's
// folder was a checkout Orca did not know: the start registered it as a project of its own.

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// orcaAgentWorktreeAdd is worktree.add on Orca: the Agent's worktree (worktreeAdd's branch and folder names) made by
// Orca as a child of the Orca worktree that is repo's checkout (agentWorktreeSource), its id the answer's
// workspace_id. The first shell Orca opens in it is Persona's (markWorktreeShell): the Agent's start closes it once
// its own tab is open there. ok is false when Orca does not run or holds no worktree there: worktreeAdd's git way, as
// before.
func (n *Node) orcaAgentWorktreeAdd(ctx context.Context, o *orcaHost, repo worktreeRepo, branch, nameHint string) (proto.WorktreeAdded, bool, error) {
	var res proto.WorktreeAdded
	src, err := o.AgentWorktreeSource(ctx, repo.root, repo.mainRoot != "")
	if errors.Is(err, host.ErrNotRunning) || err == nil && src == nil {
		return res, false, nil
	}
	if err != nil {
		return res, true, refusal("worktree_failed", gitFailure(err), nil)
	}
	base := n.worktreesDir(o, repo.name)
	candidates := []string{branch}
	if branch == "" {
		own := agentBranch(nameHint)
		candidates = []string{own}
		for i := 2; i <= 50; i++ {
			candidates = append(candidates, own+"-"+strconv.Itoa(i))
		}
	}
	for _, b := range candidates {
		dest := filepath.Join(base, herdr.WorktreeDirName(b))
		if len(candidates) > 1 && (branchExists(ctx, repo.root, b) || pathTaken(dest)) {
			continue // the agent's own name is taken: the next
		}
		if err := checkBranch(ctx, repo.root, b); err != nil {
			return res, true, err
		}
		created, err := o.CreateWorktreeUnder(ctx, src.WorktreeID, b, dest, src.WorktreeID)
		if err != nil {
			return res, true, refusal("worktree_failed", gitFailure(err), nil)
		}
		n.portableWorktreeLinks(created.Path)
		n.worktreeLocalFiles(ctx, repo.root, created.Path)
		n.markWorktreeShell(withAgentWorktree(ctx, true), o, created)
		_ = n.refreshHosts(ctx, o) // the new worktree is a workspace the start finds
		return proto.WorktreeAdded{Path: created.Path, Branch: created.Branch, Root: repo.root, WorkspaceID: proto.PaneWorkspaceID(created.SpaceID)}, true, nil
	}
	return res, true, noAgentBranch(ctx)
}
