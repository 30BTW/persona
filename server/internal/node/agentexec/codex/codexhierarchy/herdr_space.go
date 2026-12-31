package codexhierarchy

import (
	"cmp"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/proto"
)

// HerdrSpace describes one non-home Herdr workspace candidate for associating
// running, otherwise unplaced Codex root conversations. Fields are unexported
// to satisfy domainrules.
type HerdrSpace struct {
	kind     string
	id       string
	label    string
	cwd      string
	parentID string
	number   int
}

// NewHerdrSpace builds a HerdrSpace candidate from a terminal host layout entry.
func NewHerdrSpace(kind, id, label, cwd, parentID string, number int) HerdrSpace {
	return HerdrSpace{
		kind:     kind,
		id:       id,
		label:    label,
		cwd:      cwd,
		parentID: parentID,
		number:   number,
	}
}

type normalizedHerdrSpace struct {
	space HerdrSpace
	dir   string
	key   string
}

// ClearSpace removes workspace placement fields from a session.
func ClearSpace(s *proto.Session) {
	s.SpaceID, s.SpaceKind, s.SpaceName, s.SpaceIndex, s.ParentSpaceID, s.SpaceRole = "", "", "", 0, "", 0
}

// ClearSpacesFor clears workspace placement fields on every session in list
// matching pred.
func ClearSpacesFor(list []proto.Session, pred func(string) bool) {
	if pred == nil {
		return
	}
	for i := range list {
		if pred(list[i].SessionID) {
			ClearSpace(&list[i])
		}
	}
}

// HasUnplacedRunningCodexRoot reports whether list contains at least one
// eligible unplaced running Codex root session without resolving any filesystem paths.
func HasUnplacedRunningCodexRoot(list []proto.Session, excluded func(sessionID string) bool) bool {
	for i := range list {
		s := &list[i]
		if s.Agent != "codex" || s.Assistant || s.IsSubagent {
			continue
		}
		if s.SpaceID != "" || s.WorkspaceID != "" || s.PaneID != "" {
			continue
		}
		if !isRunningCodexStatus(s.Status) {
			continue
		}
		if excluded != nil && excluded(s.SessionID) {
			continue
		}
		return true
	}
	return false
}

// AssociateHerdrSpaces places running, otherwise unplaced Codex root sessions
// into a uniquely matching Herdr workspace without granting terminal
// capabilities, then propagates root placement to delegated children.
//
// Explicit terminal, workspace, desktop or runtime placement is always
// preserved. Exited or non-running threads are never associated with a
// workspace. When multiple Herdr workspaces match at the deepest matching
// directory, the session stays unplaced rather than guessing.
func AssociateHerdrSpaces(
	list []proto.Session,
	spaces []HerdrSpace,
	homeDir string,
	resolveDir func(string) string,
	excluded func(sessionID string) bool,
) {
	if len(list) == 0 {
		return
	}
	if resolveDir == nil {
		resolveDir = func(p string) string {
			return localpath.ResolveExisting(filepath.Clean(p), filepath.EvalSymlinks)
		}
	}
	homeKey := ""
	if homeDir != "" {
		if resolved := cleanAbsDir(homeDir, resolveDir); resolved != "" {
			homeKey = folderKey(resolved)
		}
	}
	candidates := make([]normalizedHerdrSpace, 0, len(spaces))
	for _, sp := range spaces {
		if sp.kind != host.Herdr && sp.kind != host.HerdrCore {
			continue
		}
		if sp.id == "" || strings.HasPrefix(sp.id, "dir:") {
			continue
		}
		dir := cleanAbsDir(sp.cwd, resolveDir)
		if dir == "" {
			continue
		}
		key := folderKey(dir)
		// Never associate with filesystem root (/) or $HOME (exact or prefix match).
		if filepath.Dir(dir) == dir || (homeKey != "" && key == homeKey) {
			continue
		}
		candidates = append(candidates, normalizedHerdrSpace{
			space: sp,
			dir:   dir,
			key:   key,
		})
	}
	if len(candidates) == 0 {
		return
	}
	var associatedRoots map[string]int
	for i := range list {
		s := &list[i]
		if s.Agent != "codex" || s.Assistant || s.IsSubagent {
			continue
		}
		if s.SpaceID != "" || s.WorkspaceID != "" || s.PaneID != "" {
			continue
		}
		if !isRunningCodexStatus(s.Status) {
			continue
		}
		if excluded != nil && excluded(s.SessionID) {
			continue
		}
		dir := cleanAbsDir(cmp.Or(s.WorkspaceCwd, s.Cwd), resolveDir)
		if dir == "" {
			continue
		}
		bestLen, bestIdx, bestCount := -1, -1, 0
		for ci, cand := range candidates {
			if !localpath.Within(dir, cand.dir) {
				continue
			}
			depth := len(cand.key)
			if depth > bestLen {
				bestLen = depth
				bestIdx = ci
				bestCount = 1
			} else if depth == bestLen {
				bestCount++
			}
		}
		if bestCount != 1 {
			continue
		}
		matched := candidates[bestIdx].space
		s.SpaceKind = matched.kind
		s.SpaceID = matched.id
		s.SpaceName = matched.label
		s.SpaceIndex = int32(matched.number)
		s.SpaceRole = proto.SessionSpaceOrdinary
		s.ParentSpaceID = matched.parentID
		if s.SessionID != "" {
			if associatedRoots == nil {
				associatedRoots = map[string]int{}
			}
			associatedRoots[s.SessionID] = i
		}
	}
	if len(associatedRoots) == 0 {
		return
	}
	propagateAssociatedHerdrSpaces(list, associatedRoots)
}

// propagateAssociatedHerdrSpaces copies Herdr space placement ONLY along
// delegated Codex subagent chains whose root was placed by AssociateHerdrSpaces.
// Non-Codex sessions, unrelated sub-sessions, and RepoRoot are never touched.
func propagateAssociatedHerdrSpaces(list []proto.Session, associatedRoots map[string]int) {
	byID := make(map[string]int, len(list))
	for i, s := range list {
		if s.SessionID != "" {
			byID[s.SessionID] = i
		}
	}
	for i := range list {
		s := &list[i]
		if s.Agent != "codex" || s.Assistant || !s.IsSubagent {
			continue
		}
		// Never overwrite explicit terminal/workspace/Orca placement on a Codex sub-session.
		if s.SpaceID != "" || s.WorkspaceID != "" || s.PaneID != "" {
			continue
		}
		visited := map[string]bool{s.SessionID: true}
		parent := s.ParentSessionID
		rootID := ""
		for parent != "" && !visited[parent] {
			visited[parent] = true
			rootID = parent
			idx, ok := byID[parent]
			if !ok {
				if s.RootSessionID != "" {
					rootID = s.RootSessionID
				}
				parent = ""
				break
			}
			parent = list[idx].ParentSessionID
		}
		if parent != "" && visited[parent] {
			continue // cycle: do not inherit
		}
		if rootID == "" {
			rootID = s.RootSessionID
		}
		rootIdx, ok := associatedRoots[rootID]
		if !ok {
			continue
		}
		root := list[rootIdx]
		s.RootSessionID = rootID
		s.SpaceID, s.SpaceKind, s.SpaceName, s.SpaceIndex = root.SpaceID, root.SpaceKind, root.SpaceName, root.SpaceIndex
		s.SpaceRole, s.ParentSpaceID = root.SpaceRole, root.ParentSpaceID
	}
}

func isRunningCodexStatus(status string) bool {
	switch status {
	case proto.StatusWorking, proto.StatusBlocked, proto.StatusIdle, proto.StatusDone:
		return true
	default:
		return false
	}
}

func cleanAbsDir(raw string, resolve func(string) string) string {
	cleaned := localpath.StripWinExtendedPath(strings.TrimSpace(raw))
	if cleaned == "" || !filepath.IsAbs(cleaned) {
		return ""
	}
	resolved := localpath.StripWinExtendedPath(strings.TrimSpace(resolve(cleaned)))
	if resolved == "" || !filepath.IsAbs(resolved) {
		return ""
	}
	return filepath.Clean(resolved)
}

func folderKey(dir string) string {
	dir = filepath.Clean(localpath.StripWinExtendedPath(dir))
	if runtime.GOOS == "windows" {
		return strings.ToLower(dir)
	}
	return dir
}
