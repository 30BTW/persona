package node

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/proto"
)

// Conversations whose agy CLI exited outside Persona are offline history (#21257). The Antigravity companion lists the
// recent conversations in agy's store whoever ran them, also those an agy in a terminal ran and has since left: its
// pane closed, agy quit, or another conversation started in it. Nothing said those had stopped, so they stayed done
// or idle, and under By Project each one's folder became a project of its own, where a Claude Code pane closed the
// same way is offline.
//
// The companion says which rows are conversations Persona neither started nor continued (agy_native; one Persona sends
// a message to is Persona's from then on, docs/integrations/runtimes.md "Antigravity CLI"). Such a row that is not
// running is listed offline when agy's presence lock (agypresence.go) is free: the file exists, so an agy CLI had the
// conversation open, and no process holds it, so that CLI has left it. Without a lock file only a conversation whose
// folder is gone is offline. A held lock, one the node cannot read, and a missing one in a folder that is still there
// leave the row as the companion says. Each list reads the locks once: a conversation an agy CLI opens right after the
// read can be offline in that list, and the next list reads its lock held. The lock is never taken (#14561), and the
// stop cause stays unknown, as for a Claude Code pane that closed: nothing says the user ended it.
//
// The row stays the companion's: its history and search keep it, and a message to it goes to the companion as before,
// which makes the conversation Persona's.
//
// A conversation whose lock is held while no pane the node knows runs it is open in agy in a terminal no engine runs
// (Warp, Terminal…). When that agy was started with a language-server token the node can read (`personad agy`,
// agyoutside.go), a message goes to it and the row stays as it is. Otherwise the node refuses to drive it
// (agy_in_terminal, agypresence.go): nothing can reach that agy's language server (#22517). Its row is listed view only
// with a reason, so the app says so before a message is typed rather than after it fails. Any row of the companion's,
// whoever started it, as the refusal is; not while the companion itself runs a turn on it.

// markAgyExited lists the companion's rows whose agy CLI exited as offline, and those an agy in an unknown terminal
// has open as view only (above).
func (n *Node) markAgyExited(list []proto.Session) {
	companion := n.runtimes.agyCompanionRows() // its rows, each true when agy_native
	if len(companion) == 0 {
		return
	}
	root := n.agyDataRoot()
	var rows []int
	var conversations, locks []string
	var inRoot []bool // the conversation is in agy's default directory, the only one whose exits are marked
	for i := range list {
		s := &list[i]
		if s.PaneID != "" || s.Starting || s.Assistant || n.runtimeAssistant(s.SessionID) {
			continue
		}
		conversation, ok := agyConversationID(s.SessionID)
		if _, listed := companion[s.SessionID]; !ok || !listed {
			continue
		}
		dir := n.agyRootKnownFor(conversation)
		rows = append(rows, i)
		conversations = append(conversations, conversation)
		locks = append(locks, filepath.Join(dir, "presence", conversation+".lock"))
		inRoot = append(inRoot, dir == root)
	}
	if len(rows) == 0 {
		return
	}
	var panes map[string]agyLivePane // read once, and only when a lock is held
	now := agyPresenceNow()
	for k, state := range agyPresenceLockSweep(locks) {
		s := &list[rows[k]]
		if state == agyLockHeld {
			if panes == nil {
				panes = n.agyLivePanes()
			}
			if _, inPane := panes[conversations[k]]; !inPane && !n.runtimes.agyCompanionOwnsWrite(conversations[k], now, now) &&
				!n.agyOutsideReachable(conversations[k]) {
				agyInTerminalRow(s)
			}
			continue
		}
		if !inRoot[k] || !companion[s.SessionID] || s.StartedByPersona || !agyAtRest(s.Status) {
			continue
		}
		switch state {
		case agyLockFree:
		case agyLockMissing:
			// The conversation must be in this data directory, so the missing file is its own.
			if !agyHasConversation(root, conversations[k]) || !folderGone(s.Cwd) {
				continue
			}
		default:
			continue
		}
		s.Status = proto.StatusOffline
		s.Background = nil // its tasks ended with the agy that ran them
	}
}

// agyInTerminalRow lists s view only: no sending, no stopping, and why.
func agyInTerminalRow(s *proto.Session) {
	caps := proto.SessionCapabilities{Read: true}
	if s.Capabilities != nil {
		caps = *s.Capabilities // the runtime's own row may be shared with its list
	}
	caps.Send, caps.Interrupt = false, false
	s.Capabilities, s.ReadOnlyReason = &caps, proto.ReadOnlyAgyTerminal
}

// agyAtRest: the companion lists the row as not running (done, idle, or a state it cannot tell).
func agyAtRest(status string) bool {
	return status == proto.StatusDone || status == proto.StatusIdle || status == proto.StatusUnknown
}

// folderGone: dir no longer exists. A row without a folder says nothing about one.
func folderGone(dir string) bool {
	if dir == "" {
		return false
	}
	_, err := os.Stat(dir)
	return errors.Is(err, fs.ErrNotExist)
}
