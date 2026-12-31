package assistant

import "github.com/nwverse/persona/server/internal/proto"

// W122BoundaryLaunchKeeper is the minimal policy-store surface keepLaunch needs.
type W122BoundaryLaunchKeeper interface {
	Keep(string, proto.AssistantWriteBoundary)
}

// W122BoundaryKeepLaunch records a process's launch boundary for Claude and
// Codex processes only.
func W122BoundaryKeepLaunch(store W122BoundaryLaunchKeeper, id, agent string, policy proto.AssistantWriteBoundary) {
	if agent == "claude" || agent == "codex" {
		store.Keep(id, policy)
	}
}
