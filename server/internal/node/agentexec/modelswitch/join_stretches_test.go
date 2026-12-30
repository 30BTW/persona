package modelswitch

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// The list leaves out every session named in another listed row's history, never the row itself, and of two records
// that still name each other the one switched away from last wins; the row shows its first stretch's title unless its
// own is manual.
func TestJoinStretches(t *testing.T) {
	t1 := time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Hour)
	off := proto.StatusOffline
	list := []proto.Session{{SessionID: "sidA", Title: "first", Status: off}, {SessionID: "sidB", Title: "codex", Status: off},
		{SessionID: "sidC", Title: "other", Status: off}}
	chains := map[string][]proto.EngineLeg{
		"sidA": {{SessionID: "sidA", Agent: "claude", Until: t1}, {SessionID: "sidB", Agent: "codex", Until: t2}},
		"sidB": {{SessionID: "sidA", Agent: "claude", Until: t1}}, // written before the switch back, not cleared since
	}
	hidden := JoinStretches(list, chains)
	if !hidden["sidB"] || hidden["sidA"] || hidden["sidC"] {
		t.Fatalf("hidden = %v", hidden)
	}
	if list[0].Title != "first" {
		t.Errorf("the conversation's own first stretch changed its title: %q", list[0].Title)
	}
	list = []proto.Session{{SessionID: "sidA", Title: "first", Status: off}, {SessionID: "sidB", Title: "codex", Status: off},
		{SessionID: "sidC", Title: "mine", TitleManual: true}}
	chains = map[string][]proto.EngineLeg{"sidB": {{SessionID: "sidA", Agent: "claude", Until: t1}},
		"sidC": {{SessionID: "sidA", Agent: "claude", Until: t1}}}
	JoinStretches(list, chains)
	if list[1].Title != "first" || list[2].Title != "mine" {
		t.Errorf("titles = %q, %q", list[1].Title, list[2].Title)
	}
	// Only a parked row goes (idle, done, offline, cut off, with no pane): not one that runs (a pane, a claude process,
	// working, unknown) or waits for the user (blocked); the row of a switch moving on (starting, a switch to the other
	// engine pending) does.
	switching := &proto.PendingSwitch{Launcher: "cx", Agent: "codex"}
	for _, tc := range []struct {
		name string
		row  proto.Session
		hide bool
	}{
		{"offline", proto.Session{Status: off}, true},
		{"interrupted", proto.Session{Status: proto.StatusInterrupted}, true},
		// the Codex thread an app-server keeps loaded after a switch to Claude Code: a message to it would fork the conversation
		{"loaded on an app-server", proto.Session{Status: proto.StatusDone, SourceKind: "codex_app_server",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true}}, true},
		{"idle with no pane", proto.Session{Status: proto.StatusIdle}, true},
		{"in a pane", proto.Session{Status: proto.StatusIdle, PaneID: "w1:p2"}, false},
		{"offline, but a pane's", proto.Session{Status: off, PaneID: "w1:p2"}, false},
		{"a claude in another terminal", proto.Session{Status: proto.StatusIdle, SourceKind: proto.SourceClaudeTerminal}, false},
		{"working elsewhere", proto.Session{Status: proto.StatusWorking}, false},
		{"blocked", proto.Session{Status: proto.StatusBlocked}, false},
		{"unknown", proto.Session{Status: proto.StatusUnknown}, false},
		{"quit as the conversation left it", proto.Session{Status: off, UpdatedAt: t1.Add(10 * time.Second)}, true},
		// resumed outside Persona's panes (an external Codex CLI, the Codex App) after the conversation moved on
		{"used since the conversation left it", proto.Session{Status: proto.StatusDone, SourceKind: "codex_history",
			UpdatedAt: t1.Add(10 * time.Minute)}, false},
		{"switching on", proto.Session{Status: proto.StatusIdle, Starting: true, SessionPending: &proto.SessionPending{PendingSwitch: switching}}, true},
		{"starting", proto.Session{Status: proto.StatusIdle, Starting: true}, false},
	} {
		tc.row.SessionID = "sidA"
		list := []proto.Session{tc.row, {SessionID: "sidB", Status: proto.StatusIdle, PaneID: "w1:p1"}}
		hidden := JoinStretches(list, map[string][]proto.EngineLeg{"sidB": {{SessionID: "sidA", Agent: "claude", Until: t1}}})
		if hidden["sidA"] != tc.hide || hidden["sidB"] {
			t.Errorf("%s: hidden = %v", tc.name, hidden)
		}
	}
}
