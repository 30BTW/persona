package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
)

func init() {
	nodeRequest(methodWorktreePrepare, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var in worktreePrepareParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		if in.Cwd != "" {
			if err := n.guardAgentDirectory(ctx, in.Cwd); err != nil {
				return nil, err
			}
		}
		if in.Composer {
			return orcahost.Composer(n.orcaWorkspace).Prepare(worktreeComposerContext(ctx, raw), in.Kind, in.WorkspaceID)
		}
		return n.worktreePrepareBranch(worktreeComposerContext(ctx, raw), in)
	})
	nodeRequest(methodWorktreeCreate, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var in localws.WorktreeCreateParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		if err := in.ValidateWorkspaceKey(); err != nil {
			return nil, err
		}
		if in.ForAgent {
			if err := n.guardAgentDirectory(ctx, in.Cwd); err != nil {
				return nil, err
			}
		}
		if in.Composer {
			return orcahost.Composer(n.orcaWorkspace).Create(worktreeComposerContext(ctx, raw), in.Kind, in.WorkspaceID.String(), raw, localws.MaxBranch)
		}
		if err := rejectComposerFields(ctx, raw); err != nil {
			return nil, err
		}
		if in.AutoName {
			if strings.TrimSpace(in.Branch) != "" || strings.TrimSpace(in.Path) != "" {
				return nil, errors.New("Choose automatic naming or an explicit branch and path")
			}
			return n.worktreeCreateAutomatic(withAgentWorktree(worktreeComposerContext(ctx, raw), in.ForAgent), in.Kind, in.WorkspaceID.String(), in.Cwd, in.ParentWorkspaceID.String())
		}
		ctx = withAgentWorktree(worktreeComposerContext(ctx, raw), in.ForAgent)
		return n.worktreeCreateFixed(ctx, in)
	})
	nodeRequest(methodWorktreeSource, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var in worktreeSourceParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return orcahost.Composer(n.orcaWorkspace).Sources(worktreeComposerContext(ctx, raw), in.Kind, in.WorkspaceID, raw)
	})
	nodeRequest(methodWorktreePreset, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var in worktreeSourceParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return orcahost.Composer(n.orcaWorkspace).SavePreset(worktreeComposerContext(ctx, raw), in.Kind, in.WorkspaceID, raw)
	})
	nodeRequest(methodWorktreeDelete, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var in worktreeSourceParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return n.worktreeDelete(worktreeComposerContext(ctx, raw), in.Kind, in.WorkspaceID, raw)
	})
	nodeRequest(methodWorktreeAdd, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		ctx = worktreeComposerContext(ctx, raw)
		var in worktreeAddParams
		_ = json.Unmarshal(raw, &in)
		return n.worktreeAdd(ctx, in.Kind, in.Cwd, in.Branch, in.NameHint)
	})
	nodeRequest(methodWorktreeStatus, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		ctx = worktreeComposerContext(ctx, raw)
		var in worktreeStatusParams
		_ = json.Unmarshal(raw, &in)
		return n.worktreeStatus(ctx, in.Kind, in.Cwd)
	})
	nodeRequest(methodWorktreeRemove, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		ctx = worktreeComposerContext(ctx, raw)
		var in worktreeRemoveParams
		_ = json.Unmarshal(raw, &in)
		return n.worktreeRemove(ctx, in.Kind, in.Path, in.DeleteBranch, in.Force)
	})
	nodeRequest(methodWorktreeSnapshot, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var in worktreeSnapshotParams
		_ = json.Unmarshal(raw, &in)
		h, _ := n.hostOfKind(in.Kind)
		return n.localWorkspace().SnapshotCheckout(ctx, h, in.Cwd, in.NameHint)
	})
	nodeRequest(methodWorktreeRename, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var in worktreeRenameParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return ok(n.renameWorktree(worktreeComposerContext(ctx, raw), in.Kind, in.WorkspaceID, in.Name))
	})
}
