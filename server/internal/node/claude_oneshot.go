package node

import (
	"io"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/proto"
)

// One-shot Claude Code (`claude -p`) transcript detection, its size/mtime
// entrypoint cache and owner-line program classification live in
// node/agentexec/claude (runflow_w9b.go, oneshot_cache.go). This file keeps the
// Node state gates and the compatibility hooks required by sibling slices.

const firstEntrypointReach = claude.FirstEntrypointReach

func readFirstEntrypoint(r io.Reader, reach int64) string {
	return claude.ReadFirstEntrypoint(r, reach)
}

// personaProjectDirs are the names Claude Code gives the projects of sessions started under Persona's state directory —
// its path, and its resolved path when links lead there, with every character but letters and digits as "-" — each
// followed by "-": a prefix of any directory under it.
func (n *Node) personaProjectDirs() []string {
	var dirs []string
	for _, dir := range []string{identity.DataDir(n.home), filepath.Join(n.home, ".persona"), filepath.Join(n.home, compat.StateDir)} {
		dirs = append(dirs, dir, realPath(dir))
	}
	return claude.PersonaProjectPrefixes(dirs)
}

// oneShotRun: the transcript at p (in project directory base) is a program's one-shot run of Claude Code that the offline
// list leaves out (see the sink rationale).
func (n *Node) oneShotRun(id, base, p string, st os.FileInfo, persona []string) bool {
	if claude.HasPersonaProjectPrefix(base, persona) {
		return false // started under Persona's state directory
	}
	if n.state != nil {
		if n.state.IsLoading() {
			return false // which sessions the node keeps state for is not known yet
		}
		if _, ok := n.state.Get(id); ok {
			return false // the node started or drove it
		}
	}
	first, last := claude.CachedEntrypoints(p, st)
	return claude.OneShotPair(first, last)
}

// oneShotIsProgram reports whether a line a one-shot run wrote is a program's prompt (ownerlines.go, #29255). The
// source/row/prefix exceptions are the sink classification; the node adds its live state book gate.
func (n *Node) oneShotIsProgram(s *proto.Session, p string, unlisted, forked map[string]bool, persona []string) bool {
	if !claude.ClassifyOneShotProgram(s, p, unlisted, forked, persona) {
		return false
	}
	if n.state != nil {
		if n.state.IsLoading() {
			return false
		}
		if _, ok := n.state.Get(s.SessionID); ok {
			return false
		}
	}
	return true
}
