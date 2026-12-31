package node

import (
	"cmp"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/node/machineops"
	usagemeterlocal "github.com/nwverse/persona/server/internal/usagemeter/local"
)

// Blocked Agent folders (node.configure agent_dirs_blocked, nodeproto.AgentDirsBlocked, #10053): the Agent folder rules
// set to Block. A session whose working folder matches is kept out of Persona on this computer, whatever runtime runs
// it: it is in no list (sessions.go, sessions_offline.go), and nothing of it is sent (events, interaction cards, notifications,
// or with the Orca bot it is a chat of, orcahost/bots_withheld.go); a permission, question or plan it asks for gets no
// decision at once, so the agent asks in its own interface. The assistant's own conversations and the sessions the hub keeps
// are never blocked. The rules set to Hide are the manager's alone: the node is not told of them. The patterns and their
// matcher live in the machineops ClaudeDirs owner; this file keeps the session-level exemptions and the on-disk fallback.

// sessionBlocked: the session is kept out by a blocked Agent folder, with the exemptions the list makes (the assistant's
// conversations, the sessions the hub keeps). cwd is the session's working folder as the caller knows it.
func (n *Node) sessionBlocked(sid, cwd string) bool {
	if n.herdrSessionIDBlocked(sid) {
		return true
	}
	if !n.claudeDirsOwner().AgentPathBlocked(cwd) {
		return false
	}
	return sid == "" || (!n.isAssistantSession(sid) && !n.listPolicy.KeepHas(sid))
}

// restBlocked: a session at rest (a transcript or rollout on disk, listed or in history) working in cwd is left out.
// A blocked Agent folder or named herdr session spares the assistant's conversations and the sessions the hub keeps
// (keep); a blocked Claude config folder does not. The herdr check goes first: it returns at once while no named
// session is blocked, so a scan does not ask isAssistantSession of every transcript for nothing (#14985).
func (n *Node) restBlocked(id, cwd string, keep map[string]bool) bool {
	if n.herdrSessionIDBlocked(id) && !keep[id] && !n.isAssistantSession(id) {
		return true
	}
	return cwd != "" && n.claudeDirsOwner().CwdBlocked(cwd) &&
		(n.claudeDirsOwner().PathBlocked(cwd) || !keep[id] && !n.isAssistantSession(id))
}

// runtimeSessionBlocked is sessionBlocked for a session a runtime package runs: cwd as the runtime gave it, else its row's.
func (n *Node) runtimeSessionBlocked(sid, cwd string) bool {
	if cwd == "" && n.runtimes != nil {
		if row, _, ok := n.runtimes.rowOf(sid); ok {
			cwd = row.Cwd
		}
	}
	return n.sessionBlocked(sid, cwd)
}

// sessionCwd is the working folder of session sid as the node knows it without reading a transcript: its live agent's,
// its runtime row's, or what the node keeps of it; "" when none says.
func (n *Node) sessionCwd(sid string) string {
	if sid == "" {
		return ""
	}
	if a, ok := n.agent(sid); ok && a.Cwd != "" {
		return a.Cwd
	}
	if n.runtimes != nil {
		if row, _, ok := n.runtimes.rowOf(sid); ok && row.Cwd != "" {
			return row.Cwd
		}
	}
	if st, ok := n.state.Get(sid); ok {
		return st.Cwd()
	}
	return ""
}

// sessionFolder is sessionCwd, else what the session's transcript says.
func (n *Node) sessionFolder(sid string) string { return cmp.Or(n.sessionCwd(sid), n.metaOf(sid).cwd) }

// loadBlockedAgentDirs takes the last patterns the hub gave (~/.persona/agent-dirs-blocked.json): a hook, a runtime's
// card or a replay of what standby kept that comes before the hub's node.configure is held to them. The file contents
// are stored raw, as written; cleaning happens when the hub sends configure.
func (n *Node) loadBlockedAgentDirs() {
	if n.dir == "" {
		return
	}
	b, err := os.ReadFile(filepath.Join(n.dir, usagemeterlocal.BlockedAgentDirsFile))
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			n.logger.Printf("blocked agent folders: %v", err)
		}
		return
	}
	var patterns []string
	if err := json.Unmarshal(b, &patterns); err != nil {
		n.logger.Printf("blocked agent folders: %v", err)
		return
	}
	n.claudeDirsOwner().LoadBlockedAgent(patterns)
}

// saveBlockedAgentDirs persists the cleaned patterns the hub configured.
func (n *Node) saveBlockedAgentDirs(patterns []string) {
	if n.dir == "" {
		return
	}
	b, _ := json.Marshal(patterns)
	if err := writeFileAtomic(filepath.Join(n.dir, usagemeterlocal.BlockedAgentDirsFile), b); err != nil {
		n.logger.Printf("blocked agent folders: %v", err)
	}
}

// claudeDirHost supplies the machineops directory owner with facts and sinks owned elsewhere in the node. The owner
// keeps the directory state, locks and decisions; these are the other owners' results and the root-side effects.
type claudeDirHost struct{ n *Node }

func (h claudeDirHost) Home() string { return h.n.home }

func (h claudeDirHost) DataDir() string { return h.n.dir }

func (h claudeDirHost) SessionScopeClaudeDir() (string, bool) {
	if h.n.sessionScope == nil {
		return "", false
	}
	return h.n.sessionScope.claude, true
}

func (h claudeDirHost) StartDir() string {
	if p := h.n.claudeStartDir.Load(); p != nil {
		return *p
	}
	return ""
}

func (h claudeDirHost) SessionConfigDirs() []string {
	if h.n.state == nil {
		return nil
	}
	return h.n.state.ConfigDirs()
}

func (h claudeDirHost) ResolveDir(dir string, deadline time.Time) (string, error) {
	return h.n.resolveReadableDir(dir, deadline)
}

func (h claudeDirHost) DirBudget() time.Duration { return h.n.dirProbes.ListBudget() }

func (h claudeDirHost) OtherPersonaProfiles() func(string) bool {
	own := h.n.lazyOwnPersona()
	return func(dir string) bool { return otherPersonaProfile(dir, own) }
}

func (h claudeDirHost) ParseSessionIdentity(path string, info os.FileInfo) (string, string, bool) {
	p, ok := h.n.cfiles.parse(path, info)
	return p.SessionID, p.Cwd, ok
}

func (h claudeDirHost) SessionDirNames(dir string) ([]string, bool) {
	return h.n.cfiles.jsonNamesSettled(dir)
}

func (h claudeDirHost) ResolveSettingsPath(path, cwd string) string {
	return resolveSessionSettingsPath(path, cwd, h.n.home)
}

func (h claudeDirHost) MissingKnownDirs(dirs []string) []string {
	if h.n.resident == nil {
		return nil
	}
	return h.n.resident.StateDirty().MissingClaudeDirs(dirs)
}

func (h claudeDirHost) RecordFoundDirs(dirs []string) {
	if h.n.resident != nil {
		h.n.resident.StateDirty().RecordFoundClaudeDirs(dirs)
	}
}

func (h claudeDirHost) ReportClaudeDirs(dirs []string) {
	if h.n.peer != nil {
		_ = h.n.peer.Notify("claude.dirs", map[string]any{"dirs": dirs})
	}
}

func (h claudeDirHost) SaveBlockedAgentDirs(patterns []string) {
	h.n.saveBlockedAgentDirs(patterns)
}

func (h claudeDirHost) InvalidateOfflineCache() {
	offlineCache.Lock()
	offlineCache.at = time.Time{}
	offlineCache.Unlock()
}

var (
	_ machineops.ClaudeDirEnvironment  = claudeDirHost{}
	_ machineops.ClaudeDirOwnership    = claudeDirHost{}
	_ machineops.ClaudeDirSessionFiles = claudeDirHost{}
	_ machineops.ClaudeDirSinks        = claudeDirHost{}
)

// claudeDirsOwner returns the constructed owner, or a temporary empty one for a hand-built Node test value that never
// ran the full constructor. The temporary owner is not written back and its process source sees nothing: it replaces
// the old scattered `cdirs == nil` guards (no known/blocked dirs, no live Claude) and never scans the host. Tests that
// need state install a real owner with newTestClaudeDirs.
func (n *Node) claudeDirsOwner() *machineops.ClaudeDirs {
	if n.claudeDirs != nil {
		return n.claudeDirs
	}
	host := claudeDirHost{n: n}
	return machineops.NewClaudeDirs(host, host, host, host, machineops.EmptyProcessSource{})
}
