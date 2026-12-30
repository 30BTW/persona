package node

import (
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	usagemeterlocal "github.com/nwverse/persona/server/internal/usagemeter/local"
)

// expandClaudeDir preserves parent components until symlinks are resolved (see usagemeter/local.ExpandClaudeDir).
func (n *Node) expandClaudeDir(dir string) string {
	return usagemeterlocal.ExpandClaudeDir(n.home, dir)
}

// claudeRound is what one list rebuild knows of Claude Code: one scan of the live processes (#19312), and the projects
// roots with every main transcript in them by session id, which a lookup per row walked again (#27051).
type claudeRound struct {
	liveClaudesSet        bool
	liveClaudesComplete   bool
	liveClaudes           []claudeProc
	liveClaudeByID        map[string]claudeProc
	claudeExistingDirsSet bool
	claudeExistingDirs    []string
	claudeProjectDirsSet  bool
	claudeProjectDirs     []string
	// claudeTranscriptIndex is nil until built; an empty one means the roots hold nothing.
	claudeTranscriptIndex map[string][]string
}

func (n *Node) existingClaudeDirsIn(pass *claudeRound) []string {
	if pass == nil {
		return n.claudeDirsOwner().ExistingDirs()
	}
	if !pass.claudeExistingDirsSet {
		pass.claudeExistingDirs = n.claudeDirsOwner().ExistingDirs()
		pass.claudeExistingDirsSet = true
	}
	return pass.claudeExistingDirs
}

// projectDirs: the projects directory of each config directory. Two config directories may share one through a
// symlink; that one is listed once.
func (n *Node) projectDirs() []string {
	return n.projectDirsFor(n.claudeDirsOwner().ExistingDirs())
}

// projectDirsIn returns projectDirs shared for one list pass: every row's transcript lookup otherwise re-runs
// directory discovery (expiry probes + resolution) even though the root set is fixed for the rebuild.
func (n *Node) projectDirsIn(pass *claudeRound) []string {
	if pass == nil {
		return n.projectDirs()
	}
	if !pass.claudeProjectDirsSet {
		pass.claudeProjectDirs = n.projectDirsFor(n.existingClaudeDirsIn(pass))
		pass.claudeProjectDirsSet = true
	}
	return pass.claudeProjectDirs
}

func (n *Node) projectDirsFor(roots []string) []string {
	return usagemeterlocal.ProjectDirs(roots, n.dirProbes.ListBudget(), n.dirReadable)
}

// claudeTranscriptIndexIn builds, once per list pass, the session-id -> main transcript paths index across the
// projects roots, from the shared directory entry cache. The per-row literal glob otherwise probes every root with an
// Lstat for each row (<rows> × <roots> syscalls per rebuild, #27051); the index turns those lookups into map hits.
// It lists the same main transcripts as globProjects("*", "*.jsonl"), applies the same scope filters, and keeps every
// copy (a session may be resumed under another project/profile) so the caller can apply newest-first selection unchanged.
func (n *Node) claudeTranscriptIndexIn(pass *claudeRound) map[string][]string {
	if pass == nil {
		return nil
	}
	if pass.claudeTranscriptIndex != nil {
		return pass.claudeTranscriptIndex
	}
	idx := make(map[string][]string)
	for _, p := range n.projectDirsIn(pass) {
		if n.sessionScope != nil && !sessionScopeWithin(n.sessionScope.claude, p) {
			continue
		}
		mains, _, _ := n.projectDirectories.walk(filepath.Clean(p), false)
		for _, path := range mains {
			if !n.scopedTranscript(path) {
				continue
			}
			id := strings.TrimSuffix(filepath.Base(path), ".jsonl")
			idx[id] = append(idx[id], path)
		}
	}
	pass.claudeTranscriptIndex = idx
	return idx
}

// globProjects globs pattern (relative to a projects directory) in every projects directory.
func (n *Node) globProjects(pattern ...string) []string {
	return n.globProjectsInDirs(n.projectDirs(), pattern...)
}

// globProjectsInPass is globProjects with the projects-directory list shared by the list pass.
func (n *Node) globProjectsInPass(pass *claudeRound, pattern ...string) []string {
	return n.globProjectsInDirs(n.projectDirsIn(pass), pattern...)
}

func (n *Node) globProjectsInDirs(dirs []string, pattern ...string) []string {
	n.projectGlobs.Add(1)
	var out []string
	for _, p := range dirs {
		if n.sessionScope != nil && !sessionScopeWithin(n.sessionScope.claude, p) {
			continue
		}
		var m []string
		if len(pattern) == 2 && pattern[0] == "*" && pattern[1] == "*.jsonl" && !hasGlobMeta(p) {
			m, _, _ = n.projectDirectories.walk(filepath.Clean(p), false)
		} else {
			m = claude.GlobLiteralLast(filepath.Join(append([]string{p}, pattern...)...))
		}
		for _, path := range m {
			if n.scopedTranscript(path) {
				out = append(out, path)
			}
		}
	}
	return out
}

// claudeSessionProc is the decoded sessions/<pid>.json the directory owner located for the pid.
func (n *Node) claudeSessionProc(pid int) (claudeProc, bool) {
	f, st, ok := n.claudeDirsOwner().SessionFileInfo(pid)
	if !ok || st == nil || st.Size() > claude.FileMaxBytes {
		return claudeProc{}, false
	}
	p, decoded := n.cfiles.parse(f, st)
	return p, decoded
}

// resolveSessionSettingsPath resolves a live process's relative --settings path against its cwd and canonicalizes it
// against the node home, matching launcher settings.
func resolveSessionSettingsPath(path, cwd, home string) string {
	resolved := claude.ResolveProcSettingsPath(path, cwd)
	if resolved == "" {
		return ""
	}
	return canonicalSettingsPath(resolved, home)
}
