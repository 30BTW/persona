package taskapp

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

// WorkspaceRepositorySet combines the board's single and repeated repository selections.
func WorkspaceRepositorySet(primary modapi.WorkspaceRepositoryID, repositories []modapi.WorkspaceRepositoryID) map[modapi.WorkspaceRepositoryID]struct{} {
	selected := make(map[modapi.WorkspaceRepositoryID]struct{}, len(repositories)+1)
	if primary != "" {
		selected[primary] = struct{}{}
	}
	for _, id := range repositories {
		if id != "" {
			selected[id] = struct{}{}
		}
	}
	return selected
}

// WorkspaceRepositoryMatches reports whether a task has any of the selected repository bindings.
func WorkspaceRepositoryMatches(repos []repositorywire.TaskRepository, selected map[modapi.WorkspaceRepositoryID]struct{}) bool {
	return len(selected) == 0 || slices.ContainsFunc(repos, func(repo repositorywire.TaskRepository) bool {
		_, matched := selected[modapi.WorkspaceRepositoryID(repo.RepoID)]
		return matched
	})
}

// WorkspaceRepositoryLabel is the display label used by the board's repository groups.
func WorkspaceRepositoryLabel(repo repositorywire.TaskRepository) string {
	return cmp.Or(repo.SourceSnapshot.Identity.Path, repo.DirectoryAlias, repo.RepoID)
}

// WorkspaceAgentProgressAt finds the latest report or visible activity of a linked Agent.
func WorkspaceAgentProgressAt(last time.Time, sessions []proto.Session, linked func(proto.Session) bool) time.Time {
	for _, session := range sessions {
		if strings.TrimSpace(session.Activity) == "" && strings.TrimSpace(session.LastText) == "" || !linked(session) {
			continue
		}
		at := cmp.Or(session.UpdatedAt, session.StateSince)
		if session.ActivityAt != nil {
			at = *session.ActivityAt
		}
		if at.After(last) {
			last = at
		}
	}
	return last
}
