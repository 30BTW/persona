package local

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// CheckoutPlace says where one kind of host keeps a repository's checkouts and which linked checkouts it made.
type CheckoutPlace interface {
	Checkouts(ctx context.Context, repo Repo) string
	Made(ctx context.Context, st proto.WorktreeStatus) bool
}

// AgentWorktreeStatus reads the Git facts and ownership of an agent worktree through the host's checkout place.
func (s *Service) AgentWorktreeStatus(ctx context.Context, cwd string, place CheckoutPlace, runtime bool) (proto.WorktreeStatus, error) {
	var st proto.WorktreeStatus
	dir := proto.ExpandHome(strings.TrimSpace(cwd), s.home)
	if dir == "" || !filepath.IsAbs(dir) {
		return st, nil
	}
	repo, err := RepoAt(ctx, dir)
	if err != nil {
		return st, nil
	}
	st.Path, st.Branch = repo.Root(), repo.Branch()
	st.Checkouts = place.Checkouts(ctx, repo)
	gitDir, err1 := AbsGit(ctx, st.Path, "--git-dir")
	common, err2 := AbsGit(ctx, st.Path, "--git-common-dir")
	if err1 != nil || err2 != nil || gitDir == common {
		return st, nil // the main checkout, not a linked worktree
	}
	st.Worktree = true
	st.Ours = place.Made(ctx, st)
	ReadStatus(ctx, &st, !runtime)
	return st, nil
}

// CheckAgentWorktreeRemoval applies Persona's removal refusals in order: not ours, an agent in the worktree, dirty,
// then unmerged. The agent check runs only after ownership and path identity are verified, so an agent starting
// during that check is observed before the removal decision.
func (s *Service) CheckAgentWorktreeRemoval(st proto.WorktreeStatus, path string, deleteBranch, force bool) error {
	if !st.Worktree || !st.Ours || st.Root == "" || realPath(filepath.Clean(path)) != realPath(st.Path) {
		return worktreeRefusal("not_our_worktree", "this folder is not a worktree Persona made", refusalData{})
	}
	if s.agentRunsIn(st.Path) {
		return worktreeRefusal("worktree_in_use", "an agent still runs in this worktree", refusalData{})
	}
	if st.Dirty > 0 && !force {
		return refusalError("worktree_dirty", "the worktree has uncommitted changes", dirtyRefusalData{Delivered: "none", Dirty: st.Dirty})
	}
	if deleteBranch && st.Unmerged > 0 && !force {
		return refusalError("worktree_unmerged", "the branch has commits that are not on the main branch",
			unmergedRefusalData{Delivered: "none", MainBranch: st.MainBranch, Unmerged: st.Unmerged})
	}
	return nil
}
