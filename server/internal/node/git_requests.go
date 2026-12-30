package node

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nwverse/persona/server/internal/proto"
)

// Read-only Git methods register through the late request table and call the
// gitops service directly; the shared admission chain still runs before lookup.
func init() {
	nodeRequest(methodGitBlob, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var p proto.GitBlobRequest
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return gitopsService(n).GitBlob(ctx, p)
	})
	nodeRequest(methodGitStatus, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var in gitStatusParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		if in.IdentityOnly {
			return gitopsService(n).GitIdentity(ctx, in.Cwd)
		}
		return gitopsService(n).GitStatus(ctx, in.Cwd)
	})
	nodeRequest(methodGitPull, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var in gitCwdParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return gitopsService(n).GitPull(ctx, in.Cwd)
	})
	nodeRequest(methodGitDiff, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var in gitDiffParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		out, truncated, err := gitopsService(n).GitDiff(ctx, in.Cwd, in.Path, in.Staged)
		if err != nil {
			return nil, err
		}
		return map[string]any{"path": in.Path, "diff": out, "truncated": truncated}, nil
	})
	nodeRequest(methodGitShow, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var in gitShowParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return gitopsService(n).GitShow(ctx, in.Cwd, in.Hash)
	})
	nodeRequest(methodGitReview, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var rv proto.GitReviewRequest
		if err := json.Unmarshal(raw, &rv); err != nil {
			return nil, err
		}
		return gitopsService(n).GitReview(ctx, rv)
	})
	nodeRequest(methodGitLog, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var in gitLogParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		list, err := gitopsService(n).GitLog(ctx, in.Cwd, in.Skip, in.Limit)
		if err != nil {
			return nil, err
		}
		return map[string]any{"commits": list}, nil
	})
}
