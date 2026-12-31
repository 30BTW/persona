// Wave 12-2 guest path core: guest-meeting directory rules, path candidate
// folding/resolution, owner-assistant/space predicates and transcript marker
// classification. The node root keeps the same symbols as compact forwards;
// this package is node-free apart from leaf identity/localpath packages.
package assistant

import (
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	execassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
)

// W122GuestMeetingRoomDir reports whether rel names one meeting room directory.
func W122GuestMeetingRoomDir(rel string) bool { return execassistant.MeetingRoomDir(rel) }

// W122GuestClaudeProjectName is the projects-folder name Claude Code gives dir.
func W122GuestClaudeProjectName(dir string) string { return execassistant.ClaudeProjectName(dir) }

// W122GuestPathFold reports whether path comparisons fold case on this platform.
func W122GuestPathFold() bool { return execassistant.GuestPathFold() }

// W122GuestFoldPath applies the platform case fold to a path.
func W122GuestFoldPath(p string) string { return execassistant.FoldGuestPath(p) }

// W122GuestPathCandidates lists the spellings a path may resolve to.
func W122GuestPathCandidates(p string, r execassistant.PathResolver) []string {
	return execassistant.GuestPathCandidates(p, r)
}

// W122GuestPathResolver builds the path resolver from the node's disk-case and
// realpath callbacks (the list pass may supply cached versions).
func W122GuestPathResolver(diskCase func(string) string, realPath func(string) string) execassistant.PathResolver {
	return execassistant.PathResolver{DiskCase: diskCase, RealPath: realPath}
}

// W122GuestDefaultPathResolver is the uncached filesystem resolver.
func W122GuestDefaultPathResolver() execassistant.PathResolver {
	return execassistant.DefaultPathResolver()
}

// W122GuestPathEqualOrUnder reports candidate equal to or nested under target.
func W122GuestPathEqualOrUnder(candidate, target string) bool {
	return execassistant.PathEqualOrUnder(candidate, target)
}

// W122GuestRootSpellings returns the state-root spellings for one root name.
func W122GuestRootSpellings(dirs []string, name string, r execassistant.PathResolver) []string {
	return execassistant.GuestRootSpellings(dirs, name, r)
}

// W122GuestAnyFoldPrefix reports whether any candidate path is under a root.
func W122GuestAnyFoldPrefix(cands, roots [][]string) bool {
	return execassistant.AnyFoldPrefix(cands, roots)
}

// W122GuestMeetingRoomCwdIn reports cwd is a meeting room under one of bases.
func W122GuestMeetingRoomCwdIn(cwd string, bases []string, r execassistant.PathResolver) bool {
	return execassistant.MeetingRoomCwdIn(cwd, bases, r)
}

// W122GuestExtensionGuestDir reports cwd is an extension guest directory.
func W122GuestExtensionGuestDir(cwd string, bases []string, r execassistant.PathResolver) bool {
	return execassistant.ExtensionGuestDir(cwd, bases, r)
}

// W122GuestOwnerAssistantOrSpacePath reports whether cwd sits in an owner
// assistant, manager or space/track directory.
func W122GuestOwnerAssistantOrSpacePath(cwd string, personaDirs []string, realPath func(string) string, r execassistant.PathResolver) bool {
	trackMap := identity.TrackDirs()
	tracks := make([]string, 0, len(trackMap))
	for td := range trackMap {
		tracks = append(tracks, td)
	}
	return execassistant.IsOwnerAssistantOrSpacePath(cwd, tracks, personaDirs, identity.SpaceHealth,
		func(dir string) bool { return identity.IsAssistantDir(dir) || identity.InSpace(dir) }, realPath, r)
}

// W122GuestInsideOwnerAssistantDir reports whether cwd is inside an owner
// assistant or space directory.
func W122GuestInsideOwnerAssistantDir(cwd string, personaDirs []string, r execassistant.PathResolver) bool {
	return execassistant.IsInsideOwnerAssistantDir(cwd, personaDirs, identity.SpaceHealth, r)
}

// W122GuestWorkspaceDiskCase resolves path's disk spelling, reusing the pass's
// name cache when one is present.
func W122GuestWorkspaceDiskCase(path string, names *localpath.DiskNames) string {
	if names == nil {
		return localpath.DiskCase(path)
	}
	return localpath.DiskCaseIn(path, names)
}

// W122GuestProjectMarkers is the portable subset of the node's ownPersona project
// markers the transcript classification reads.
type W122GuestProjectMarkers struct {
	meetingProjects []string
	guestProjects   []string
}

// NewW122GuestProjectMarkers builds transcript project markers.
func NewW122GuestProjectMarkers(meetingProjects, guestProjects []string) W122GuestProjectMarkers {
	return W122GuestProjectMarkers{meetingProjects: meetingProjects, guestProjects: guestProjects}
}

// W122GuestTranscriptPath classifies a Claude transcript as guest/meeting using
// the node-supplied project markers and platform fold mode.
func W122GuestTranscriptPath(src string, fold bool, own func() W122GuestProjectMarkers) (guest, meeting bool) {
	return execassistant.GuestTranscriptPath(src, fold, func() execassistant.ProjectMarkers {
		m := own()
		return execassistant.ProjectMarkers{
			MeetingProjects: m.meetingProjects,
			GuestProjects:   m.guestProjects,
		}
	})
}
