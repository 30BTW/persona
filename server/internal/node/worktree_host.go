package node

import (
	"context"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr/classic"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/proto"
)

// repoOfWorkspace finds the repository of a workspace the host lists, and the host that makes its worktrees. Without
// a workspace, cwd names the repository. Its deepest holding space is used only when its matched directory is inside
// that repository; an ancestor space can belong to a different repository. It returns the workspace it used.
func (n *Node) repoOfWorkspace(ctx context.Context, kind, workspace, cwd string) (host.Host, string, localws.Repo, error) {
	var repo localws.Repo
	if workspace == "" && cwd == "" {
		return nil, "", repo, errors.New("workspace_id is required")
	}
	if kind = spaceHostKind(kind); kind == "" {
		kind = n.defaultKind()
	}
	if _, runtime := engineRuntimes[kind]; runtime && n.hosts.Get(kind) == nil {
		return nil, "", repo, localws.WorktreeUnsupported(kind) // Paseo, Cindy: a runtime, not a terminal host with workspaces
	}
	h, err := n.hostOfKind(kind)
	if err != nil {
		return nil, "", repo, err
	}
	if !localws.CanWorktree(h) {
		return nil, "", repo, localws.WorktreeUnsupported(h.Kind())
	}
	if workspace == "" {
		dir := proto.ExpandHome(cwd, n.home)
		space, err := spaceHoldingDirectory(ctx, h, dir)
		if err != nil && !errors.Is(err, localws.ErrNoHoldingSpace) {
			return nil, "", repo, err
		}
		// The requested Git directory is authoritative, even when no terminal space holds it.
		// Only a matched directory within that repository may supply a workspace ID.
		dir, err = gitopsService(n).GitDir(dir)
		if err != nil {
			return nil, "", repo, err
		}
		repo, err = localws.RepoAt(ctx, dir)
		if err == nil && space.Workspace() != "" && localws.Within(space.Cwd(), realPath(repo.Root())) {
			workspace = space.Workspace()
		}
		return h, workspace, repo, err
	}
	dir, err := n.gitDirOf(ctx, "", workspace, kind)
	if err != nil {
		return nil, "", repo, err
	}
	dir, err = gitopsService(n).GitDir(dir)
	if err != nil {
		return nil, "", repo, localws.ComposerError(ctx, "workspace_dir_unknown")
	}
	if repo, err = localws.RepoAt(ctx, dir); err != nil {
		return nil, "", repo, err
	}
	return h, workspace, repo, nil
}

// spaceHoldingDirectory retains the directory that matched, including herdr's workspace source metadata.
func spaceHoldingDirectory(ctx context.Context, h host.Host, dir string) (localws.SpaceCandidate, error) {
	var directorySpaces func(context.Context) ([]localws.SpaceCandidate, bool, error)
	if source, ok := h.(interface {
		DirectorySpaces(context.Context) ([]classic.SpaceDirectory, error)
	}); ok {
		directorySpaces = func(ctx context.Context) ([]localws.SpaceCandidate, bool, error) {
			raw, err := source.DirectorySpaces(ctx)
			if err != nil {
				return nil, true, err
			}
			out := make([]localws.SpaceCandidate, 0, len(raw))
			for _, s := range raw {
				out = append(out, localws.NewSpaceCandidate(s.Workspace, s.Cwd, s.Fallback))
			}
			return out, true, nil
		}
	}
	return localws.HostHoldingSpace(ctx, h, dir, directorySpaces, unsupported)
}

// worktreePrepare is what the dialog starts from: the repository, the branch the workspace is on, and the directory
// checkouts of this repository go under.
func (n *Node) worktreePrepare(ctx context.Context, kind, workspace, cwd string) (proto.WorktreePrepare, error) {
	if rt, runtime, err := n.worktreeRuntime(ctx, kind); runtime { // an engine runtime makes them (runtimeworkspaces.go)
		if err != nil {
			return proto.WorktreePrepare{}, err
		}
		return n.runtimeWorktreePrepare(ctx, rt, workspace, cwd)
	}
	h, _, repo, err := n.repoOfWorkspace(ctx, kind, workspace, cwd)
	if err != nil {
		return proto.WorktreePrepare{}, err
	}
	if err = localws.RequireCommit(ctx, repo); err != nil {
		return proto.WorktreePrepare{}, err
	}
	return proto.WorktreePrepare{Root: repo.Root(), RepoName: repo.Name(), Branch: repo.Branch(), Path: n.localWorkspace().CheckoutsDir(h, repo.Name()),
		ChooseParent: h.Kind() == host.Orca, AutomaticName: true, WorkspaceReceipts: h.Kind() != host.Orca}, nil
}

func (n *Node) worktreePrepareBranch(ctx context.Context, in worktreePrepareParams) (proto.WorktreePrepare, error) {
	prep, err := n.worktreePrepare(ctx, in.Kind, in.WorkspaceID, in.Cwd)
	if err != nil || in.Branch == "" {
		return prep, err
	}
	return n.localWorkspace().PrepareBranch(ctx, prep, in.Branch, in.AllowUntracked)
}

func (n *Node) worktreeCreateFixed(ctx context.Context, in localws.WorktreeCreateParams) (proto.WorktreeCreateResult, error) {
	var res proto.WorktreeCreateResult
	in.Branch = strings.TrimSpace(in.Branch)
	if rt, runtime, err := n.worktreeRuntime(ctx, in.Kind); runtime {
		if err != nil {
			return res, err
		}
		if in.OpenWorkspace != nil && !*in.OpenWorkspace {
			return res, errors.New("open_workspace=false is supported only on classic herdr or Orca")
		}
		return n.localWorkspace().CreateWorktreeOnce(ctx, in, false, func() (proto.WorktreeCreateResult, error) {
			return n.runtimeWorktreeCreate(ctx, rt, in.WorkspaceID.String(), in.Cwd, in.Branch, in.Path, in.ParentWorkspaceID.String())
		})
	}
	h, workspace, repo, err := n.repoOfWorkspace(ctx, in.Kind, in.WorkspaceID.String(), in.Cwd)
	if err != nil {
		return res, err
	}
	return n.localWorkspace().CreateFixedWorktree(ctx, h, workspace, repo, in)
}

func (n *Node) worktreeCreateAutomatic(ctx context.Context, kind, workspace, cwd, parent string) (proto.WorktreeCreateResult, error) {
	var res proto.WorktreeCreateResult
	if rt, runtime, err := n.worktreeRuntime(ctx, kind); runtime { // the runtime names them (runtimeworkspaces.go)
		if err != nil {
			return res, err
		}
		return n.runtimeWorktreeCreateAutomatic(ctx, rt, workspace, cwd, parent)
	}
	h, workspace, repo, err := n.repoOfWorkspace(ctx, kind, workspace, cwd)
	if err != nil {
		return res, err
	}
	return n.localWorkspace().WorktreeCreateAutomatic(ctx, h, workspace, repo, parent)
}
