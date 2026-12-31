package node

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// sessionFromProcess reads the session a pane's claude runs from ~/.claude/sessions/<pid>.json, which Claude Code
// keeps current (a /clear moves it to a new session id). The pane's pid is cached for a minute; not finding it only
// for a few seconds: right after node starts the claudes' config directories are not all known yet, and a minute of
// "no pid file" let a stale pane binding show another session after every redeploy (2026-10-31).
func (n *Node) sessionFromProcess(pane string) string {
	return n.sessionFromProcessIn(pane, nil)
}

func (n *Node) sessionFromProcessIn(pane string, liveByPID map[int]claudeProc) string {
	retry := panePIDRetry
	if n.freshPane(pane) {
		retry = 0 // its claude is about to write the file: look every refresh, so the pane shows within a second of it
	}
	n.mu.Lock()
	c, ok := n.panePIDs[pane]
	n.mu.Unlock()
	if !ok || time.Since(c.checked) > time.Minute || (c.pid == 0 && time.Since(c.checked) > retry) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		pids, err := n.paneProcesses(ctx, pane)
		cancel()
		if err != nil {
			return n.sessionOfPIDIn(pane, c.pid, liveByPID) // the pid found before, as the other hosts' refreshes read it
		}
		c = panePID{checked: time.Now()}
		for _, pid := range pids {
			if p, hit := liveByPID[pid]; hit && p.SessionID != "" {
				c.pid = pid
				break
			}
		}
		if c.pid == 0 {
			for _, pid := range pids {
				if _, _, found := n.claudeDirsOwner().SessionFileInfo(pid); found {
					c.pid = pid
					break
				}
			}
		}
		n.mu.Lock()
		n.panePIDs[pane] = c
		n.mu.Unlock()
	}
	return n.sessionOfPIDIn(pane, c.pid, liveByPID)
}

// sessionFromKnownProcess is sessionFromProcess without asking the pane's host: from the pid an earlier look found,
// however long ago ("" when none was found).
func (n *Node) sessionFromKnownProcess(pane string) string {
	return n.sessionFromKnownProcessIn(pane, nil)
}

func (n *Node) sessionFromKnownProcessIn(pane string, liveByPID map[int]claudeProc) string {
	n.mu.Lock()
	c := n.panePIDs[pane]
	n.mu.Unlock()
	return n.sessionOfPIDIn(pane, c.pid, liveByPID)
}

// sessionOfPID is the session the claude with pid runs, from its sessions/<pid>.json; with the file gone the pane's pid
// is forgotten, and the next look at the pane finds it again.
func (n *Node) sessionOfPID(pane string, pid int) string {
	return n.sessionOfPIDIn(pane, pid, nil)
}

func (n *Node) sessionOfPIDIn(pane string, pid int, liveByPID map[int]claudeProc) string {
	if pid == 0 {
		return ""
	}
	if p, hit := liveByPID[pid]; hit && p.SessionID != "" {
		return p.SessionID
	}
	f, st, ok := n.claudeDirsOwner().SessionFileInfo(pid)
	if !ok {
		n.mu.Lock()
		if c, exists := n.panePIDs[pane]; exists && c.pid == pid { // not a newer pid a concurrent look just found
			delete(n.panePIDs, pane) // claude exited / restarted: look again next time
		}
		n.mu.Unlock()
		return ""
	}
	if st != nil && st.Size() <= claude.FileMaxBytes {
		if p, decoded := n.cfiles.parse(f, st); decoded {
			return p.SessionID
		}
		return ""
	}
	return readClaudeSessionID(f)
}

// readClaudeSessionID reads the session id out of a claude's sessions/<pid>.json ("" when missing or invalid).
func readClaudeSessionID(path string) string { return nodeclient.ReadClaudeSessionID(path) }

// panePIDRetry: how soon a pane whose claude had no sessions/<pid>.json is looked at again; a fresh pane's
// (freshPane) every refresh while its claude starts.
const panePIDRetry = 5 * time.Second

// freshPaneGrace: how long a claude pane that appeared after node started goes without a guessed session. A claude
// writes its sessions/<pid>.json a few seconds after it starts (four or five on Windows), and until its first prompt it
// has no transcript of its own: a guess then is the newest transcript in the directory, an older session, which the
// pane showed for those seconds (2026-11-04, #1980). Past the grace a claude that never writes the file (older Claude
// Code) is guessed as before.
const freshPaneGrace = 20 * time.Second

// notePanes remembers when each claude pane without a host session id was first seen, and forgets the panes gone. The
// panes of the first call are there since before node started: zero, never fresh. Callers hold n.mu.
func (n *Node) notePanes(unknown []host.Agent) {
	first := n.paneSeen == nil
	if first {
		n.paneSeen = map[string]time.Time{}
	}
	now, here := time.Now(), make(map[string]bool, len(unknown))
	for _, a := range unknown {
		here[a.PaneID] = true
		if _, ok := n.paneSeen[a.PaneID]; !ok && !first {
			n.paneSeen[a.PaneID] = now
		} else if !ok {
			n.paneSeen[a.PaneID] = time.Time{}
		}
	}
	for p := range n.paneSeen {
		if !here[p] {
			delete(n.paneSeen, p)
		}
	}
}

// freshPane: the pane's claude appeared after node started, less than freshPaneGrace ago.
func (n *Node) freshPane(pane string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	t, ok := n.paneSeen[pane]
	return ok && !t.IsZero() && time.Since(t) < freshPaneGrace
}

type panePID struct {
	pid     int
	checked time.Time
}

// noteProcessSession remembers the session the pane's own claude process named (sessions/<pid>.json).
// A later look that cannot read the process keeps this instead of a stale start/hook binding or the newest
// transcript. A new process file replaces it. Callers do not hold n.mu.
func (n *Node) noteProcessSession(pane, id string) {
	if pane == "" || !validID(id) {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.processSessions == nil {
		n.processSessions = map[string]string{}
	}
	n.processSessions[pane] = id
}

// processSession is the session noteProcessSession remembers for pane, "" when none.
func (n *Node) processSession(pane string) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.processSessions[pane]
}

// bindPaneSeen records that session id was just seen to run in pane at the time seen tells, zero when its agent is not
// up yet. A session that takes the pane over has it as its RanAt, but not a process of the node's own: an assistant's
// pane is only the one the node was started in, and observedRunning leaves it out too.
func (n *Node) bindPaneSeen(pane, id string, seen func() time.Time) {
	if pane == "" || (!validID(id) && !cursor.EIsCursorSessionID(id)) {
		return
	}
	var previous string
	previous = n.state.RecordBinding(id, pane, func(record func(time.Time)) string {
		n.mu.Lock()
		defer n.mu.Unlock()
		prev := n.panes.Bind(n.paneGrants(), pane, id)
		if mark := n.agentTerms[pane]; prev != "" && prev != id && mark == prev && host.ParsePane(pane).Kind == host.Orca {
			delete(n.agentTerms, pane)
		}
		if prev == id || n.processes.Has(id) {
			record(time.Time{})
		} else {
			record(seen())
		}
		return prev
	})
	if ref := host.ParsePane(pane); previous != "" && previous != id && ref.Kind == host.Orca {
		if h, ok := n.hosts.Get(host.Orca).(*orcaHost); ok {
			h.mu.Lock()
			if h.agentTabs[ref.ID].id == previous {
				delete(h.agentTabs, ref.ID)
			}
			h.mu.Unlock()
		}
		n.state.DropOrcaReceipt(previous, pane)
	}
}

// reissueReadonlyGrant serves a Herdr restore reissue through the pane book's atomic bind. The state record's seen
// timestamp is written only when the book granted the token; a pane already held by another session is left
// untouched (no rebind, no revoke of the current grant, no bind of the late token).
func (n *Node) reissueReadonlyGrant(token, pane, session string, grace time.Duration, seen func() time.Time) bool {
	if pane == "" || (!validID(session) && !cursor.EIsCursorSessionID(session)) {
		return false
	}
	granted := false
	n.state.RecordBinding(session, pane, func(record func(time.Time)) string {
		n.mu.Lock()
		defer n.mu.Unlock()
		previous, ok := n.panes.BindGrantOnReissue(n.paneGrants(), token, pane, session, grace)
		if !ok {
			return previous
		}
		granted = true
		if previous == session || n.processes.Has(session) {
			record(time.Time{})
		} else {
			record(seen())
		}
		return previous
	})
	return granted
}

// observePlacement reads the current pane book under the node lock for a scan write: it reports the pane holder, id's
// own placement and the seen instant; the storage layer writes the record from these values while holding the
// persistence lock.
func (n *Node) observePlacement(pane, id string, seen func() time.Time, found func(holder, at string, ran time.Time)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	v := n.panes.View()
	at := v.PaneOf(id, pane)
	var ran time.Time
	if at != "" && !n.processes.Has(id) {
		ran = seen()
	}
	found(v.Session(pane), at, ran)
}

// forgetPane drops every binding of pane, a tab the engine just made: the node's, with a row that waited there, and the
// pane an older session's record keeps, which the hub hands back on every connection (record.Store.Panes). herdr numbers its
// workspaces again after a restart: a Codex started there was listed as the older session, left as an extra row (#14682).
func (n *Node) forgetPane(pane string) {
	if pane == "" {
		return
	}
	n.mu.Lock()                              // a binding under way writes its record first, for the look below to find (record.Store.RecordBinding)
	n.panes.ForgetPane(n.paneGrants(), pane) // the row's record is among those below
	n.mu.Unlock()
	if n.state != nil {
		n.state.ForgetTab(pane)
	}
}

// guessSession picks a transcript for an agent herdr could not identify. Claude sets the terminal title to the
// session's AI title, so a title match wins; otherwise the newest unclaimed transcript in the project directory.
func (n *Node) guessSession(a host.Agent, taken map[string]host.Agent) string {
	if a.Cwd == "" {
		return ""
	}
	files := n.globProjects(nonAlnum.ReplaceAllString(a.Cwd, "-"), "*.jsonl")
	title := strings.TrimSpace(a.Title)
	best, bestT := "", time.Time{}
	for _, p := range files {
		id := strings.TrimSuffix(filepath.Base(p), ".jsonl")
		if _, used := taken[id]; used || !validID(id) {
			continue
		}
		st, err := os.Stat(p)
		if err != nil {
			continue
		}
		if title != "" && n.meta(p, st).title == title {
			return id
		}
		if st.ModTime().After(bestT) {
			best, bestT = id, st.ModTime()
		}
	}
	return best
}
