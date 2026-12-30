package standing

import (
	"context"
	"path"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
)

// scopeMatches uses the node's local Git metadata, never a card's repository name or path basename.
// Repository subdirectory grants retain that relative boundary in another linked worktree. Independent clones require separate grants.
func scopeMatches(ctx context.Context, p Source, machine, directory, cwd string) (bool, error) {
	if !cardpolicy.ValidStandingDirectory(directory) || !path.IsAbs(cwd) || strings.Contains(cwd, "\\") {
		return false, nil
	}
	if !strings.Contains(cwd, "/../") && !strings.HasSuffix(cwd, "/..") {
		cwd = path.Clean(cwd)
		if cwd == directory {
			return true, nil
		}
	}
	grant, ok1 := ReadIdentity(ctx, p, machine, directory)
	task, ok2 := ReadIdentity(ctx, p, machine, cwd)
	return ok1 && ok2 && cardpolicy.ScopeMatchesIdentity(grant, task), nil
}

func directoryContains(scope, cwd string) bool {
	return scope == cwd || strings.HasPrefix(cwd, scope+"/")
}
