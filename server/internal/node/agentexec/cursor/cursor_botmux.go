package cursor

import (
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// IsBotmux: a is a Cursor session botmux runs.
func IsBotmux(a host.Agent) bool { return a.Agent == "cursor" && botmuxPane(a.PaneID) }

func botmuxPane(pane string) bool { return host.ParsePane(pane).Kind == host.Botmux }

// BotmuxThreads maps the pane of each Cursor session botmux runs to the row id of its conversation: the one botmux
// itself says it runs (host.Agent.AgentSession). The transcript is never searched for the botmux id: the people of the
// topic write in it, and one could name another session's id. A session without a well-formed id (before its first
// turn) is left out.
func BotmuxThreads(agents []host.Agent) map[string]string {
	out := map[string]string{}
	for _, a := range agents {
		if !IsBotmux(a) {
			continue
		}
		if native, ok := ECursorNativeID(IDPrefix + a.SessionID()); ok {
			out[a.PaneID] = IDPrefix + native
		}
	}
	return out
}

// PaneSnapshot is SnapshotAt for a pane's conversation. In a pane botmux runs, each user line says who wrote it
// (Snapshot.Botmux): a topic's lines are not all the owner's.
func (c *HistoryStore) PaneSnapshot(pane, key, native, path string) (*Snapshot, error) {
	s, err := c.SnapshotAt(key, native, path)
	if err != nil || !botmuxPane(pane) {
		return s, err
	}
	return s.Botmux(), nil
}

// StoredSnapshot is SnapshotLookup for a conversation read from disk. botmux is the session of botmux that runs it or
// last did ("" none): its lines are a topic's then too, as in PaneSnapshot.
func (c *HistoryStore) StoredSnapshot(home, id string, enabled bool, botmux string) (*Snapshot, error) {
	s, err := c.SnapshotLookup(home, id, enabled)
	if err != nil || botmux == "" {
		return s, err
	}
	return s.Botmux(), nil
}

// DecoratePane fills a pane's row from its transcript ("" none yet). botmux often runs dozens of sessions at once, more
// than the parsed transcripts kept, so of theirs only the file's end is read (DecorateRow).
func (c *PaneStore) DecoratePane(s *proto.Session, history *HistoryStore, pane, key, native, path string, makeSnippet func(string) string) {
	if path == "" {
		return
	}
	if botmuxPane(pane) {
		c.DecorateRow(s, path, makeSnippet)
		return
	}
	if snap, err := history.SnapshotAt(key, native, path); err == nil {
		DecoratePaneSession(s, snap, makeSnippet)
	}
}

// Status is ResolvePaneStatus over a pane's own reports. botmux reports the whole state of its sessions, so theirs is
// taken as it is.
func (c *PaneStore) Status(a host.Agent, baseStatus string, now time.Time, transcriptOf func(string) string, fallbackPath func() string) string {
	if IsBotmux(a) {
		return a.AgentStatus
	}
	r, hooked := c.Report(a.PaneID)
	return ResolvePaneStatus(baseStatus, r, hooked, now, transcriptOf, c.TranscriptEnded, fallbackPath)
}
