package node

import (
	"context"
	"os/exec"
	"time"

	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/node/workspace/gitops"
)

// Git primitives the rest of the node root still calls directly (checkpoint
// rewind, workspace and delivery reads). They are the same local workspace
// Git runners the gitops package uses, so there is one implementation.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	return localws.Git(ctx, dir, args...)
}

func gitCmd(ctx context.Context, dir string, args ...string) *exec.Cmd {
	return localws.GitCmd(ctx, dir, args...)
}

func gitTimed(ctx context.Context, dir string, timeout time.Duration, args ...string) (string, error) {
	return localws.GitTimed(ctx, dir, timeout, args...)
}

// prWireMap rebuilds the legacy git.pr map. An absent PR is an untyped nil so the wire and the white-box assertion
// out["pr"] == nil hold; a present PR is the value (not a pointer) the existing tests type-assert.
func prWireMap(pr *gitops.GitPR, branch string) map[string]any {
	m := map[string]any{"branch": branch}
	if pr == nil {
		m["pr"] = nil
	} else {
		m["pr"] = *pr
	}
	return m
}
