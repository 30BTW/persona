package node

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/node/workspace"
	"github.com/nwverse/persona/server/internal/proto"
)

func init() {
	nodeRPC("worktree.project_groups", func(n *Node, ctx context.Context, raw json.RawMessage) (proto.ProjectGroupsResult, error) {
		return termhost.ProjectGroups(worktreeComposerContext(ctx, raw), n.hosts, n.sessionScope != nil, raw)
	})
}

func worktreeComposerContext(ctx context.Context, raw json.RawMessage) context.Context {
	var in struct {
		Locale string `json:"locale"`
	}
	_ = json.Unmarshal(raw, &in)
	return i18n.With(ctx, i18n.Resolve(in.Locale))
}

func composerError(ctx context.Context, key string, args ...i18n.Args) error {
	return localws.ComposerError(ctx, key, args...)
}

func rejectComposerFields(ctx context.Context, raw json.RawMessage) error {
	present, err := workspace.ContainsComposerFields(raw)
	if err != nil || !present {
		return err
	}
	return composerError(worktreeComposerContext(ctx, raw), "composer_required")
}

func (orcaLocal) ComposerRepo(ctx context.Context, path string) (proto.WorktreePrepare, error) {
	repo, err := localws.RepoAt(ctx, path)
	if err != nil {
		return proto.WorktreePrepare{}, err
	}
	if err = localws.RequireCommit(ctx, repo); err != nil {
		return proto.WorktreePrepare{}, err
	}
	return proto.WorktreePrepare{Root: repo.Root(), RepoName: repo.Name(), Branch: repo.Branch()}, nil
}

func (orcaLocal) CheckBranch(ctx context.Context, dir, branch string) error {
	return localws.CheckBranch(ctx, dir, branch)
}
func (orcaLocal) BranchExists(ctx context.Context, dir, branch string) bool {
	return localws.BranchExists(ctx, dir, branch)
}

// Composer operations use runtime identities, never a client-supplied checkout path. Legacy branch/path creation
// remains available to old clients and other terminal hosts.
func (n *Node) orcaWorkspace(ctx context.Context, kind, id string) (*orcahost.Host, orcahost.Worktree, []orcahost.Worktree, func(), error) {
	if kind != "orca" || id == "" {
		return nil, orcahost.Worktree{}, nil, nil, composerError(ctx, "workspace_required")
	}
	h, err := n.hostOfKind(kind)
	if err != nil {
		return nil, orcahost.Worktree{}, nil, nil, err
	}
	o, ok := h.(*orcaHost)
	if !ok {
		return nil, orcahost.Worktree{}, nil, nil, composerError(ctx, "unavailable")
	}
	w, trees, err := o.ComposerWorkspace(ctx, id)
	return o.Host, w, trees, func() { _ = n.refreshHosts(ctx, o) }, err
}
