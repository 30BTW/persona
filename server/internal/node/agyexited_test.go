package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// Which of the Antigravity companion's rows the node lists offline because their agy CLI exited (#21257): a row the
// companion marks agy_native that is not running, whose presence lock is free, or missing with its folder gone. A held
// lock with no pane the node knows lists any of its rows view only with the reason (#22517). Every other row keeps what
// the companion says, and the lock is only ever read through the probe.
func TestMarkAgyExited(t *testing.T) {
	const id = "agy-" + agyTestID
	here, gone := t.TempDir(), filepath.Join(t.TempDir(), "removed")
	task := []proto.BackgroundTask{{ID: agyTestID + "/task-1", Kind: "monitor"}}
	for _, c := range []struct {
		name     string
		row      proto.Session
		native   bool         // the companion's agy_native
		lock     agyLockState // what the probe says
		noBrain  bool         // the conversation is not in the node's agy data directory
		offline  bool
		viewOnly bool // listed view only: an agy in a terminal no engine runs has it open
	}{
		{name: "its CLI exited", row: proto.Session{Status: proto.StatusDone, Cwd: here, Background: task}, native: true, lock: agyLockFree, offline: true},
		{name: "idle, its CLI exited", row: proto.Session{Status: proto.StatusIdle, Cwd: here}, native: true, lock: agyLockFree, offline: true},
		{name: "a state the companion cannot tell, its CLI exited", row: proto.Session{Status: proto.StatusUnknown, Cwd: here}, native: true, lock: agyLockFree, offline: true},
		{name: "a CLI holds it", row: proto.Session{Status: proto.StatusDone, Cwd: here}, native: true, lock: agyLockHeld, viewOnly: true},
		{name: "a CLI holds it in a folder that is gone", row: proto.Session{Status: proto.StatusDone, Cwd: gone}, native: true, lock: agyLockHeld, viewOnly: true},
		{name: "a CLI holds one Persona continued", row: proto.Session{Status: proto.StatusIdle, Cwd: here}, lock: agyLockHeld, viewOnly: true},
		{name: "a CLI holds one Persona started", row: proto.Session{Status: proto.StatusDone, Cwd: here, StartedByPersona: true}, lock: agyLockHeld, viewOnly: true},
		{name: "a CLI holds it while it works", row: proto.Session{Status: proto.StatusWorking, Cwd: here, Capabilities: &proto.SessionCapabilities{Read: true, Send: true, Interrupt: true}}, native: true, lock: agyLockHeld, viewOnly: true},
		{name: "a CLI holds it in another data directory", row: proto.Session{Status: proto.StatusDone, Cwd: here}, native: true, lock: agyLockHeld, noBrain: true, viewOnly: true},
		{name: "a CLI holds the assistant's", row: proto.Session{Status: proto.StatusDone, Cwd: here, Assistant: true}, native: true, lock: agyLockHeld},
		{name: "a CLI holds one starting", row: proto.Session{Status: proto.StatusIdle, Cwd: here, Starting: true}, native: true, lock: agyLockHeld},
		{name: "the lock cannot be read", row: proto.Session{Status: proto.StatusDone, Cwd: here}, native: true, lock: agyLockUnknown},
		{name: "the lock cannot be read in a folder that is gone", row: proto.Session{Status: proto.StatusDone, Cwd: gone}, native: true, lock: agyLockUnknown},
		{name: "never in a CLI, its folder there", row: proto.Session{Status: proto.StatusDone, Cwd: here}, native: true, lock: agyLockMissing},
		{name: "never in a CLI, its folder gone", row: proto.Session{Status: proto.StatusDone, Cwd: gone}, native: true, lock: agyLockMissing, offline: true},
		{name: "no folder at all", row: proto.Session{Status: proto.StatusDone}, native: true, lock: agyLockMissing},
		{name: "folder gone, in another data directory", row: proto.Session{Status: proto.StatusDone, Cwd: gone}, native: true, lock: agyLockMissing, noBrain: true},
		{name: "working", row: proto.Session{Status: proto.StatusWorking, Cwd: here}, native: true, lock: agyLockFree},
		{name: "waiting on the user", row: proto.Session{Status: proto.StatusBlocked, Cwd: here}, native: true, lock: agyLockFree},
		{name: "starting", row: proto.Session{Status: proto.StatusIdle, Cwd: here, Starting: true}, native: true, lock: agyLockFree},
		{name: "Persona started it", row: proto.Session{Status: proto.StatusDone, Cwd: here, StartedByPersona: true}, native: true, lock: agyLockFree},
		{name: "the assistant's", row: proto.Session{Status: proto.StatusDone, Cwd: here, Assistant: true}, native: true, lock: agyLockFree},
		{name: "Persona continued it", row: proto.Session{Status: proto.StatusDone, Cwd: here}, lock: agyLockFree},
		{name: "already stopped", row: proto.Session{Status: proto.StatusOffline, Cwd: here}, native: true, lock: agyLockFree, offline: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			n, _, home := herdrNode(t)
			root := filepath.Join(home, "agy")
			t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", root)
			if len(c.row.Background) > 0 {
				agyTestFile(t, root, agyTestID, agyExitTestTranscript)
			} else if !c.noBrain {
				if err := os.MkdirAll(filepath.Join(root, "brain", agyTestID), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			withAgyExitProcesses(t, nil, nil, false)
			var asked []string
			sweep := agyPresenceLockSweep
			agyPresenceLockSweep = func(paths []string) []agyLockState {
				asked = append(asked, paths...)
				states := make([]agyLockState, len(paths))
				for i := range states {
					states[i] = c.lock
				}
				return states
			}
			t.Cleanup(func() { agyPresenceLockSweep = sweep })

			row := c.row
			row.SessionID, row.Agent, row.Title = id, agyAgent, "Look at the logs"
			n.runtimes = newRuntimeRegistry()
			h := n.runtimes.add(nil)
			h.ready, h.hello.Runtime = true, agyRuntimeID
			extras := agyRowExtras{}
			if c.native {
				extras.native = map[string]bool{id: true}
			}
			n.runtimes.setSessionList(h, []proto.Session{row}, extras, nil)

			list := []proto.Session{row}
			n.markAgyExited(list)
			if got := list[0].Status == proto.StatusOffline; got != c.offline {
				t.Fatalf("offline %v (%s), want %v", got, list[0].Status, c.offline)
			}
			if got := list[0].ReadOnlyReason == proto.ReadOnlyAgyTerminal; got != c.viewOnly {
				t.Fatalf("view only %v (%q), want %v", got, list[0].ReadOnlyReason, c.viewOnly)
			}
			if caps := list[0].Capabilities; c.viewOnly && (caps == nil || !caps.Read || caps.Send || caps.Interrupt) {
				t.Fatalf("a view-only row's capabilities: %+v", caps)
			} else if !c.viewOnly && caps != c.row.Capabilities {
				t.Fatalf("capabilities changed: %+v", caps)
			}
			if c.row.Capabilities != nil && !c.row.Capabilities.Send {
				t.Fatal("the companion's own row was changed")
			}
			if c.offline && c.row.Status != proto.StatusOffline {
				if list[0].Background != nil || list[0].Capabilities != nil {
					t.Fatalf("an exited row keeps %+v, capabilities %+v", list[0].Background, list[0].Capabilities)
				}
			}
			for _, p := range asked {
				if want := filepath.Join(root, "presence", agyTestID+".lock"); p != want {
					t.Fatalf("probed %s, want %s", p, want)
				}
			}
		})
	}
}

// Only the companion's own rows, on its connection now: a row it no longer lists as agy_native keeps its status, though
// its lock is read (a terminal may hold it, #22517); one another runtime lists, a daemon's and a pane's are left alone
// and never asked about.
func TestMarkAgyExitedOnlyTheCompanionsRows(t *testing.T) {
	n, _, home := herdrNode(t)
	root := filepath.Join(home, "agy")
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", root)
	probed := 0
	sweep := agyPresenceLockSweep
	agyPresenceLockSweep = func(paths []string) []agyLockState {
		probed += len(paths)
		states := make([]agyLockState, len(paths))
		for i := range states {
			states[i] = agyLockFree
		}
		return states
	}
	t.Cleanup(func() { agyPresenceLockSweep = sweep })
	const (
		companion = "agy-" + agyTestID
		other     = "agy-" + agyOtherTestID
	)
	done := func(id string) proto.Session {
		return proto.Session{SessionID: id, Agent: agyAgent, Status: proto.StatusDone, Cwd: home}
	}
	n.runtimes = newRuntimeRegistry()
	agy := n.runtimes.add(nil)
	agy.ready, agy.hello.Runtime = true, agyRuntimeID
	daemon := n.runtimes.add(nil)
	daemon.ready, daemon.hello.Runtime, daemon.daemon = true, agyRuntimeID, "remote"
	n.runtimes.setSessionList(agy, []proto.Session{done(companion)}, agyRowExtras{}, nil)
	n.runtimes.setSessionList(daemon, []proto.Session{done(other)}, agyRowExtras{native: map[string]bool{other: true}}, nil)

	list := []proto.Session{done(companion), done(other), {SessionID: agyTestRow, Agent: agyAgent, Status: proto.StatusDone, PaneID: agyTestPane}}
	n.markAgyExited(list)
	for _, s := range list {
		if s.Status != proto.StatusDone {
			t.Fatalf("%s: %s", s.SessionID, s.Status)
		}
	}
	if probed != 1 {
		t.Fatalf("the probe was asked about %d locks, want the companion's row's", probed)
	}

	// The companion marks its row now: that one goes offline, and only its lock is asked about.
	n.runtimes.setSessionList(agy, []proto.Session{done(companion)}, agyRowExtras{native: map[string]bool{companion: true}}, nil)
	n.markAgyExited(list)
	if list[0].Status != proto.StatusOffline || list[1].Status != proto.StatusDone || list[2].Status != proto.StatusDone || probed != 2 {
		t.Fatalf("after the companion marked its row: %s %s %s, %d probed", list[0].Status, list[1].Status, list[2].Status, probed)
	}
}

// The companion's hidden row fields come from one read of its push: agy_native only as true on a valid id, beside the
// pane tasks it hides (agy_pane_background).
func TestAgyRowExtrasFrom(t *testing.T) {
	x := agyRowExtrasFrom([]byte(`{"sessions":[
		{"session_id":"agy-` + agyTestID + `","agy_native":true},
		{"session_id":"agy-` + agyOtherTestID + `","agy_native":false,"agy_pane_background":[{"id":"t1","kind":"monitor"}]},
		{"session_id":"not an id","agy_native":true},
		{"session_id":"agy-33333333-4444-4555-8666-777777777777"}]}`))
	if len(x.native) != 1 || !x.native["agy-"+agyTestID] {
		t.Fatalf("native: %v", x.native)
	}
	if len(x.background) != 1 || len(x.background["agy-"+agyOtherTestID]) != 1 {
		t.Fatalf("background: %v", x.background)
	}
	if x := agyRowExtrasFrom([]byte(`{"sessions":[{"session_id":"agy-` + agyTestID + `"}]}`)); x.native != nil || x.background != nil {
		t.Fatalf("a push that says neither: %+v", x)
	}
}

// A held lock is not a terminal Persona cannot reach when a pane the node knows runs the conversation (a message goes
// to that pane) or when the companion's own turn wrote it: those rows keep Send (#22517).
func TestMarkAgyExitedHeldButReachable(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", filepath.Join(home, "agy"))
	sweep := agyPresenceLockSweep
	agyPresenceLockSweep = func(paths []string) []agyLockState {
		states := make([]agyLockState, len(paths))
		for i := range states {
			states[i] = agyLockHeld
		}
		return states
	}
	t.Cleanup(func() { agyPresenceLockSweep = sweep })
	row := func(conversation string) proto.Session {
		return proto.Session{SessionID: "agy-" + conversation, Agent: agyAgent, Status: proto.StatusIdle, Cwd: home}
	}
	n.runtimes = newRuntimeRegistry()
	h := n.runtimes.add(nil)
	h.ready, h.hello.Runtime = true, agyRuntimeID
	n.runtimes.setSessionList(h, []proto.Session{row(agyTestID), row(agyOtherTestID)}, agyRowExtras{}, nil)
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, agyTestID)) // the first is open in a pane
	n.runtimes.mu.Lock()
	n.runtimes.agyWork = map[string]*agyCompanionTurn{agyOtherTestID: {inFlight: 1}} // the companion runs the second
	n.runtimes.mu.Unlock()

	list := []proto.Session{row(agyTestID), row(agyOtherTestID)}
	n.markAgyExited(list)
	for _, s := range list {
		if s.ReadOnlyReason != "" || s.Capabilities != nil {
			t.Fatalf("%s listed view only: %q %+v", s.SessionID, s.ReadOnlyReason, s.Capabilities)
		}
	}
	n.runtimes.mu.Lock()
	delete(n.runtimes.agyWork, agyOtherTestID)
	n.runtimes.mu.Unlock()
	n.markAgyExited(list)
	if list[1].ReadOnlyReason != proto.ReadOnlyAgyTerminal || list[0].ReadOnlyReason != "" {
		t.Fatalf("after the companion's turn: %q, %q", list[0].ReadOnlyReason, list[1].ReadOnlyReason)
	}
}

const agyExitTestTranscript = `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Run the monitor"}
{"step_index":1,"type":"GENERIC","status":"RUNNING","content":"Tool is running as a background task with task id: ` + agyTestID + `/task-1\nTask Description: Monitor a long command"}
{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","content":"The monitor is running."}
`

func withAgyExitProcesses(t *testing.T, procs map[int]proc, err error, acp bool) {
	t.Helper()
	oldProcs, oldACP := agyListProcs, agyIsACP
	agyListProcs = func(context.Context) (map[int]proc, error) { return procs, err }
	agyIsACP = func(int) bool { return acp }
	t.Cleanup(func() { agyListProcs, agyIsACP = oldProcs, oldACP })
}

func TestAgyExitedBackgroundLiveness(t *testing.T) {
	const sid = "agy-" + agyTestID
	unrelatedACP := map[int]proc{42: {cmd: "agy", ppid: os.Getpid()}}
	for _, c := range []struct {
		name       string
		lock       agyLockState
		procs      map[int]proc
		processErr error
		acpProcess bool
		acpReport  *bool
		inFlight   bool
		paneOnly   bool
		invalid    bool
		partial    bool
		fullTail   string
		offline    bool
	}{
		{name: "Windows process has exited", lock: agyLockUnprobed, offline: true},
		{name: "no presence file after exit", lock: agyLockMissing, offline: true},
		{name: "companion projects work only for a pane", lock: agyLockUnprobed, paneOnly: true, offline: true},
		{name: "held lock", lock: agyLockHeld},
		{name: "Windows CLI process is alive", lock: agyLockUnprobed, procs: map[int]proc{42: {cmd: "AGY.EXE"}}},
		{name: "daemon is alive without the Unix lock", lock: agyLockFree, procs: map[int]proc{42: {cmd: "agy"}}},
		{name: "lock unreadable", lock: agyLockUnknown},
		{name: "process table unreadable", lock: agyLockUnprobed, processErr: errors.New("process snapshot failed")},
		{name: "older companion with an unattributed ACP process", lock: agyLockFree, procs: unrelatedACP, acpProcess: true},
		{name: "another ACP session under this node", lock: agyLockUnprobed, procs: unrelatedACP, acpProcess: true, acpReport: proto.Bool(false), offline: true},
		{name: "an external ACP could own the conversation", lock: agyLockUnprobed, procs: map[int]proc{42: {cmd: "agy"}}, acpProcess: true, acpReport: proto.Bool(false)},
		{name: "companion reports this session loaded", lock: agyLockUnprobed, acpReport: proto.Bool(true)},
		{name: "node is sending through the companion", lock: agyLockFree, inFlight: true},
		{name: "transcript unreadable", lock: agyLockFree, invalid: true},
		{name: "transcript write incomplete", lock: agyLockFree, partial: true},
		{name: "full transcript has a newer unfinished turn", lock: agyLockFree,
			fullTail: `{"step_index":3,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"A new turn"}` + "\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			n, _, home := herdrNode(t)
			root := filepath.Join(home, "agy")
			t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", root)
			withAgyExitProcesses(t, c.procs, c.processErr, c.acpProcess)
			oldSweep := agyPresenceLockSweep
			agyPresenceLockSweep = func([]string) []agyLockState { return []agyLockState{c.lock} }
			t.Cleanup(func() { agyPresenceLockSweep = oldSweep })

			input := agyExitTestTranscript
			if c.partial {
				input += `{"step_index":3`
			}
			transcript := agyTestFile(t, root, agyTestID, input)
			full := filepath.Join(root, "brain", agyTestID, agyFullTranscriptPath)
			if c.fullTail != "" {
				agyTestWrite(t, full, input+c.fullTail)
			}
			if c.invalid {
				if err := os.Mkdir(full, 0o700); err != nil {
					t.Fatal(err)
				}
			}

			n.runtimes = newRuntimeRegistry()
			h := n.runtimes.add(nil)
			h.ready, h.hello.Runtime = true, agyRuntimeID
			tasks := []proto.BackgroundTask{{ID: agyTestID + "/task-1", Kind: "shell"}}
			wire := map[string]any{"session_id": sid, "cwd": home, "status": proto.StatusWorking, "agy_native": true}
			if c.acpReport != nil {
				wire["agy_acp_active"] = *c.acpReport
			}
			if c.paneOnly {
				wire["agy_pane_background"] = tasks
			} else {
				wire["background"] = tasks
			}
			push, err := json.Marshal(map[string]any{"sessions": []any{wire}})
			if err != nil {
				t.Fatal(err)
			}
			(&RuntimeHost{reg: n.runtimes}).event(h, "runtime.sessions", push)
			if c.inFlight {
				finish := n.runtimes.agyWorkBegin(h, "session.send", sid)
				defer finish(nil, false)
			}

			wantStatus, wantCount := proto.StatusWorking, 1
			if c.offline {
				wantStatus, wantCount = proto.StatusOffline, 0
			}
			if got := listed(t, n)[sid]; got.Status != wantStatus || len(got.Background) != wantCount ||
				len(got.BackgroundEnded()) != 0 {
				t.Fatalf("status=%q background=%v completed=%v, want %q with %d running",
					got.Status, got.Background, got.BackgroundEnded(), wantStatus, wantCount)
			}
			if raw, err := os.ReadFile(transcript); err != nil || string(raw) != input {
				t.Fatalf("transcript changed, read error=%v", err)
			}
		})
	}
}
