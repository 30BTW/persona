package node

import (
	"os"
	"path/filepath"
	"strconv"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
)

// A Claude session already open in another client — Claude's desktop app, a terminal Persona does not drive — is not
// resumed from the phone: a second `claude --resume` would write the same transcript as the one running. Without a
// terminal host Persona cannot see those as live (they list as not running), so the check is on the session files
// every running claude writes (sessions/<pid>.json in its config directory).

// Refusals of a start or resume, with nothing started or typed (the app shows the reason): a running claude has the
// session open; the machine's engine (herdr) is not running or not installed.
const (
	openElsewhere = "open_elsewhere"
	engineMissing = "engine_missing"
)

// claudeOpenElsewhere is the running claude that has session id open, outside any pane Persona drives (callers ask
// for sessions with no live agent), and where it runs (whereOpen).
func (n *Node) claudeOpenElsewhere(id string) (pid int, where string, ok bool) {
	return n.claudeOpenElsewhereExcept(id)
}

// claudeOpenElsewhereExcept is claudeOpenElsewhere while ignoring the node-owned process identities in
// excludePids: the warm compaction heal passes its own live process group leader (the tracked *exec.Cmd pid).
// A sessions/<pid>.json written by that process itself — or by a shell wrapper's child Claude Code in the same
// process group (Claude launches with osproc.GroupAttr/Setpgid) — is the node's own lock file, not a Claude
// opened in another client, and must not skip the heal (#24951). A live record for the same session id whose
// pid is outside those owned identities (a desktop app, a terminal Persona does not drive) still reports open
// elsewhere, so the warm block keeps its kill guard. The post-stop guard inside healClaudeContextOverflowTranscript
// still calls the unfiltered claudeOpenElsewhere after the owned pid is reaped, as defense in depth.
func (n *Node) claudeOpenElsewhereExcept(id string, excludePids ...int) (pid int, where string, ok bool) {
	if id == "" {
		return 0, "", false
	}
	procs := n.liveClaudes()
	evidence := make([]claude.BgProc, 0, len(procs))
	for _, c := range procs {
		evidence = append(evidence, claudeEvidence(c))
	}
	return claude.OpenElsewhere(evidence, id, excludePids...)
}

// claudeProc is a running claude's sessions/<pid>.json: the session it has open and how it runs it.
type claudeProc struct {
	pid        int
	SessionID  string `json:"sessionId"`
	Entrypoint string `json:"entrypoint"`
	Cwd        string `json:"cwd"`
	Name       string `json:"name"`
	// NameSource says where Name came from: "derived" is the one Claude Code makes up itself, its directory's base
	// name and two hex digits ("home-a8"); "user", "peer", "collision", "auto" and "hook" are names something chose.
	NameSource string `json:"nameSource"`
	// Kind is "interactive" for a claude in a terminal, "bg" for a background session Claude's daemon runs; Status is
	// busy, idle, shell (idle with background commands running) or waiting (claudebg.go).
	Kind   string `json:"kind"`
	Status string `json:"status"`
	// StatusUpdatedAt is when Status was last written, in Unix milliseconds (0 from a Claude Code that writes none).
	StatusUpdatedAt int64 `json:"statusUpdatedAt"`
	// ParkedJobID is set while an interactive claude has sent its own session to the background (claudebg.go).
	ParkedJobID string `json:"parkedJobId"`
	JobID       string `json:"jobId"` // a background session's job (claudebg.go)
	Spare       bool   `json:"spare"` // a warm background process no session has claimed yet
	StartedAt   int64  `json:"startedAt"`
	// ProcStart is when that process started, as Claude Code writes it (on Linux the starttime of /proc/<pid>/stat): a
	// file left by a claude that exited names a pid that may belong to another program by now.
	ProcStart string `json:"procStart"`
	// The claude's peer inbox (claudepeer.go): where it listens and the protocol it speaks.
	MessagingSocketPath string `json:"messagingSocketPath"`
	PeerProtocol        int    `json:"peerProtocol"`
	// Tmux is the pane Claude Code says it runs in ("orc:@11.%11", its session:window.pane), "" for one that is not in
	// tmux: the approval in such a pane can be answered from the app (#2562).
	Tmux string `json:"tmux"`
	dir  string // the sessions directory the file is in (its key file is next to it)
}

// runningPIDsFrom is how many sessions/<pid>.json make liveClaudes read the running pids first: about where a read of
// /proc (0.9 ms with 450 processes) costs what checking that many files one by one does.
var runningPIDsFrom = 200 // a variable so tests can take the list for a few files

// liveClaudes reads the sessions/<pid>.json of every claude still running, in every config directory, once per pid.
// The list calls it on every rebuild (once a second): a directory is listed again only once it changed, and a file is
// read again only once it changed (claudefiles.go). Most files there are left by claudes that exited; on Linux those
// whose pid no process has are passed over by name (runningPIDs), so a pass costs what the running claudes cost.
func (n *Node) liveClaudes() []claudeProc {
	return n.liveClaudesInDirs(n.claudeDirsOwner().ExistingDirs())
}

func (n *Node) liveClaudesInDirs(configDirs []string) []claudeProc {
	procs, _ := n.liveClaudesInDirsChecked(configDirs)
	return procs
}

// liveClaudesInDirsChecked scans configDirs for running Claude sessions and reports whether every
// sessions directory and candidate session file was read completely without errors (fail-closed).
func (n *Node) liveClaudesInDirsChecked(configDirs []string) ([]claudeProc, bool) {
	n.liveClaudeScans.Add(1)
	var out []claudeProc
	dirs, listed, complete := claude.ScanSessionFiles(&n.cfiles.dirs, configDirs, runningPIDsFrom, runningPIDs,
		func(p int, sessions, f string, st os.FileInfo) (matched, failed bool) {
			c, ok, gone := n.cfiles.parseChecked(f, st)
			if !ok {
				return false, !gone
			}
			c.pid, c.dir = p, sessions
			if !sameProcess(p, claudeFileStart(c.ProcStart)) {
				return false, false
			}
			out = append(out, c)
			return true, false
		})
	n.cfiles.keep(dirs, listed)
	return out, complete
}

// liveClaudesIn returns liveClaudes() at most once per list pass when pass is non-nil.
func (n *Node) liveClaudesIn(pass *claudeRound) []claudeProc {
	procs, _ := n.liveClaudesCheckedIn(pass)
	return procs
}

// liveClaudesCheckedIn returns liveClaudesIn together with whether the process scan completed
// without directory or session-file errors.
func (n *Node) liveClaudesCheckedIn(pass *claudeRound) ([]claudeProc, bool) {
	if pass == nil {
		return n.liveClaudesInDirsChecked(n.claudeDirsOwner().ExistingDirs())
	}
	if !pass.liveClaudesSet {
		pass.liveClaudes, pass.liveClaudesComplete = n.liveClaudesInDirsChecked(n.existingClaudeDirsIn(pass))
		pass.liveClaudesSet = true
	}
	return pass.liveClaudes, pass.liveClaudesComplete
}

// liveClaudeByIDIn looks up session id in the pass's cached liveClaudes() scan, indexing by session id on first lookup.
func (n *Node) liveClaudeByIDIn(id string, pass *claudeRound) (claudeProc, bool) {
	if pass == nil {
		for _, c := range n.liveClaudes() {
			if c.SessionID == id {
				return c, true
			}
		}
		return claudeProc{}, false
	}
	live := n.liveClaudesIn(pass)
	if pass.liveClaudeByID == nil && len(live) > 0 {
		pass.liveClaudeByID = make(map[string]claudeProc, len(live))
		for _, c := range live {
			if _, exists := pass.liveClaudeByID[c.SessionID]; !exists {
				pass.liveClaudeByID[c.SessionID] = c
			}
		}
	}
	c, ok := pass.liveClaudeByID[id]
	return c, ok
}

// liveClaudeForPID locates and verifies a single live Claude process's sessions/<pid>.json,
// checking pid's own CLAUDE_CONFIG_DIR first (so alias/wrapper launchers with custom config
// directories or non-claude binary names work immediately without waiting for the 30s scan),
// then known config directories and the default directory.
func (n *Node) liveClaudeForPID(pid int) (claudeProc, bool) {
	if pid <= 0 {
		return claudeProc{}, false
	}
	// A process in a child Linux PID namespace writes sessions/<inner-pid>.json using its container PID,
	// never sessions/<host-pid>.json. Checking only the inner PID avoids reading a stale host-PID file.
	filePID := pid
	if inner := hostproc.ProcInnerNSPID(pid); inner > 0 {
		filePID = inner
	}
	var dirs []string
	if n.sessionScope != nil {
		dirs = []string{n.sessionScope.claude}
	} else {
		if dir := n.claudeDirsOwner().ProcessConfigDir(pid); dir != "" {
			dirs = append(dirs, dir)
		}
		dirs = append(dirs, n.claudeDirsOwner().ExistingDirs()...)
		if def := n.claudeDirsOwner().DefaultDir(); def != "" {
			dirs = append(dirs, def)
		}
	}
	seen := map[string]bool{}
	name := filepath.Join("sessions", strconv.Itoa(filePID)+".json")
	for _, dir := range dirs {
		f := n.claudeDirsOwner().SessionFileIn(dir, name)
		if f == "" || seen[f] {
			continue
		}
		seen[f] = true
		st, err := os.Stat(f)
		if err != nil || st.Size() > claude.FileMaxBytes {
			continue
		}
		c, ok := n.cfiles.parse(f, st)
		if !ok || c.Spare || c.SessionID == "" {
			continue
		}
		c.pid, c.dir = pid, filepath.Dir(f)
		if !sameProcess(pid, claudeFileStart(c.ProcStart)) {
			continue
		}
		return c, true
	}
	return claudeProc{}, false
}

// openElsewhereRefusal is the refusal for a resume of a session open in another client, nil when none has it open,
// passing over the processes in excludePids (claudeOpenElsewhereExcept). Its words name no device. The `where` value
// and the fallback wording are the Claude driver's; the node attaches the RPC vocabulary and pid data.
func (n *Node) openElsewhereRefusal(id string, excludePids ...int) error {
	pid, where, ok := n.claudeOpenElsewhereExcept(id, excludePids...)
	if !ok {
		return nil
	}
	return refusal(openElsewhere, claude.OpenElsewhereMessage(where), map[string]any{"pid": pid, "where": where})
}
