// Package ownerlines tells the manager what was written into this computer's Agent sessions and who sent it: the
// report of their new lines (report.go) and the search for the session whose tool call sent a line (senders.go).
//
//persona:layer application
package ownerlines

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// Node is what a connection's node knows that the report and the matcher ask for while a round runs.
type Node interface {
	// Echoed gives items of session the client_msg_id of the app's sends they are.
	Echoed(session string, items []proto.Item) []proto.Item
	// TranscriptDirs are Claude Code's projects directories and the homes of Codex, which may name one twice.
	TranscriptDirs() (projects, codexHomes []string)
}

// Poll is what one poll of the session list knows of the sessions it listed.
type Poll interface {
	// Visible are the ids of the sessions the manager may see; nil: all of them.
	Visible(list []proto.Session) map[string]bool
	IsAssistant(id string) bool
	// Transcript is the path of the session's transcript, "" for none.
	Transcript(id string) string
	OneShots() OneShots
}

// Connection is one connection's part: whether its manager takes the report, the report it feeds and the node's sender
// matcher. The zero Connection takes no lines; Bind comes before anything else but Configure.
type Connection struct {
	node    Node
	logf    func(string, ...any)
	taken   atomic.Bool // the manager named assistantwire.ManagerFeatureOwnerLines in node.configure
	senders senderIndex // the sending calls in this disk's transcripts

	mu     sync.Mutex
	report *Report // a resident node's, carried from connection to connection (Adopt), else made on first use
}

// Bind says whose connection it is, before the node serves; what the matcher read is kept under dir.
func (c *Connection) Bind(node Node, dir string, logf func(string, ...any)) {
	c.node, c.logf = node, logf
	c.senders.path = filepath.Join(dir, sendersCacheFile)
}

// Configure takes what a node.configure says of the manager's features: full is a manager's whole configuration, where
// features left out are none; a partial one that leaves them out changes nothing.
func (c *Connection) Configure(features *[]string, full bool) {
	if features != nil || full {
		c.taken.Store(features != nil && slices.Contains(*features, assistantwire.ManagerFeatureOwnerLines))
	}
}

// Adopt makes r, which outlives the connection, the report it feeds.
func (c *Connection) Adopt(r *Report) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.report = r
}

// Stop ends the connection's report when the process ends with it.
func (c *Connection) Stop() { c.fed().Stop() }

// fed is the report this connection feeds: the one adopted, else one of its own over the same file.
func (c *Connection) fed() *Report {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.report == nil {
		c.report = New(identity.HomeDir(), c.logf)
	}
	return c.report
}

// Feed hands the report the poll's rows whose transcript grew, while the manager takes it. Its lines go to manager.
func (c *Connection) Feed(manager buswire.Caller, list []proto.Session, poll Poll) {
	if !c.taken.Load() {
		return
	}
	r := c.fed()
	visible := poll.Visible(list)
	oneShots := sync.OnceValue(poll.OneShots) // read only when a row is handed on
	var rows []ownerRow
	for i := range list {
		s := &list[i]
		id := s.SessionID
		if !ownerMayType(s) || visible != nil && !visible[id] || poll.IsAssistant(id) || !r.grew(id, s.Rev) {
			continue
		}
		path := poll.Transcript(id)
		if path == "" {
			continue
		}
		rows = append(rows, ownerRow{session: id, path: path, runtime: s.Agent, workspace: s.SpaceName, tab: s.SlotName,
			cwd: s.Cwd, title: s.Title, pane: s.PaneID, program: oneShots().program(s, path)})
	}
	r.feed(&ownerRound{
		rows: rows,
		send: func(ctx context.Context, lines []assistantwire.OwnerLine) error {
			_, err := buswire.Call(ctx, manager, assistantwire.OwnerLinesMethod, assistantwire.OwnerLinesRequest{Lines: lines})
			return err
		},
		echo:    c.node.Echoed,
		senders: c.findSenders,
	})
}

// ownerMayType: not a conversation of the assistant's, a subagent's ("<session>@<agent>") nor a health conversation.
func ownerMayType(s *proto.Session) bool {
	return nodeclient.ValidSessionID(s.SessionID) && !s.Assistant && !strings.Contains(s.SessionID, "@") &&
		identity.SpaceOf(s.Cwd) != identity.SpaceHealth
}

// OneShots tells whose one-shot runs of Claude Code (`claude -p`) are a program's (#29255).
type OneShots struct {
	unlisted, forked map[string]bool
	projects         []string
	records          *record.Store
}

// NewOneShots knows the transcripts a runtime names as its own (unlisted), the sessions Persona forked, the names of
// the projects under Persona's state directory, and the sessions the node keeps state for.
func NewOneShots(unlisted, forked map[string]bool, projects []string, records *record.Store) OneShots {
	return OneShots{unlisted: unlisted, forked: forked, projects: projects, records: records}
}

// program reports whether a line a one-shot run wrote in s, whose transcript is at path, is a program's prompt: none is
// while the node's state still loads, nor in a session the node keeps state for.
func (o OneShots) program(s *proto.Session, path string) bool {
	if !claude.ClassifyOneShotProgram(s, path, o.unlisted, o.forked, o.projects) {
		return false
	}
	if o.records != nil {
		if o.records.IsLoading() {
			return false
		}
		if _, ok := o.records.Get(s.SessionID); ok {
			return false
		}
	}
	return true
}
