//go:build !node_shard || node_agy

package node

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/proto"
)

// Pure companion-row offline / view-only projection matrix tests live in
// server/internal/node/agentexec/agy/exited_test.go. Keep the runtimeRegistry,
// RuntimeHost, and listed() Node integration tests and shared helpers here.

// Only the companion's own rows, on its connection now: a row it no longer lists as agy_native keeps its status, though
// its lock is read (a terminal may hold it, #22517); one another runtime lists, a daemon's and a pane's are left alone
// and never asked about.
func TestMarkAgyExitedOnlyTheCompanionsRows(t *testing.T) {
	n, _, home := herdrNode(t)
	root := filepath.Join(home, "agy")
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", root)
	probed := 0
	withAgyLockSweep(t, agyLockFree, func(paths []string) { probed += len(paths) })
	const companion, other = "agy-" + agyTestID, "agy-" + agyOtherTestID
	done := func(id string) proto.Session {
		return proto.Session{SessionID: id, Agent: agyAgent, Status: proto.StatusDone, Cwd: home}
	}
	agy := newAgyCompanion(n)
	daemon := n.runtimes.add(nil)
	daemon.ready, daemon.hello.Runtime, daemon.daemon = true, agyRuntimeID, "remote"
	n.runtimes.setSessionList(agy, []proto.Session{done(companion)}, agyRowExtras{}, nil)
	n.runtimes.setSessionList(daemon, []proto.Session{done(other)}, agyRowExtras{native: map[string]bool{other: true}}, nil)

	list := []proto.Session{done(companion), done(other), {SessionID: agyTestRow, Agent: agyAgent, Status: proto.StatusDone, PaneID: agyTestPane}}
	n.markAgyExitedIn(list, nil)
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
	n.markAgyExitedIn(list, nil)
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
	withAgyLockSweep(t, agyLockHeld, nil)
	row := func(conversation string) proto.Session {
		return proto.Session{SessionID: "agy-" + conversation, Agent: agyAgent, Status: proto.StatusIdle, Cwd: home}
	}
	h := newAgyCompanion(n)
	n.runtimes.setSessionList(h, []proto.Session{row(agyTestID), row(agyOtherTestID)}, agyRowExtras{}, nil)
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, agyTestID)) // the first is open in a pane
	n.runtimes.mu.Lock()
	n.runtimes.agyWork = map[string]*agy.WorkTurn{agyOtherTestID: {InFlight: 1}} // the companion runs the second
	n.runtimes.mu.Unlock()

	list := []proto.Session{row(agyTestID), row(agyOtherTestID)}
	n.markAgyExitedIn(list, nil)
	for _, s := range list {
		if s.ReadOnlyReason != "" || s.Capabilities != nil {
			t.Fatalf("%s listed view only: %q %+v", s.SessionID, s.ReadOnlyReason, s.Capabilities)
		}
	}
	n.runtimes.mu.Lock()
	delete(n.runtimes.agyWork, agyOtherTestID)
	n.runtimes.mu.Unlock()
	n.markAgyExitedIn(list, nil)
	if list[1].ReadOnlyReason != proto.ReadOnlyAgyTerminal || list[0].ReadOnlyReason != "" {
		t.Fatalf("after the companion's turn: %q, %q", list[0].ReadOnlyReason, list[1].ReadOnlyReason)
	}
}

const agyExitTestTranscript = `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Run the monitor"}
{"step_index":1,"type":"GENERIC","status":"RUNNING","content":"Tool is running as a background task with task id: ` + agyTestID + `/task-1\nTask Description: Monitor a long command"}
{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","content":"The monitor is running."}
`

func newAgyCompanion(n *Node) *runtimeConn {
	n.runtimes = newRuntimeRegistry()
	h := n.runtimes.add(nil)
	h.ready, h.hello.Runtime = true, agyRuntimeID
	return h
}

func withAgyLockSweep(t *testing.T, state agyLockState, onPaths func([]string)) {
	t.Helper()
	withAgyPresenceHooks(t, func(path string) agyLockState {
		if onPaths != nil {
			onPaths([]string{path})
		}
		return state
	}, nil)
}

func withAgyExitProcesses(t *testing.T, procs map[int]proc, err error, acp bool) {
	t.Helper()
	oldProcs, oldArgv := agyListProcs, processArgv
	agyListProcs = func(context.Context) (map[int]proc, error) { return procs, err }
	processArgv = func(int) ([]string, error) {
		if acp {
			return []string{"agy", "acp"}, nil
		}
		return []string{"agy"}, nil
	}
	t.Cleanup(func() { agyListProcs, processArgv = oldProcs, oldArgv })
}

func TestAgyExitedBackgroundLiveness(t *testing.T) {
	const sid = "agy-" + agyTestID
	unrelatedACP := map[int]proc{42: {cmd: "agy", ppid: os.Getpid()}}
	endedAt := time.Now().UTC().Truncate(time.Second).Add(-10 * time.Second)
	for _, c := range []struct {
		name, status, fullTail                                                           string
		lock                                                                             agyLockState
		procs                                                                            map[int]proc
		processErr                                                                       error
		acpReport                                                                        *bool
		acpProcess, inFlight, paneOnly, subagent, withLog, withEnded, checkRead, invalid bool
		partial, offline                                                                 bool
	}{
		{name: "Windows process has exited", lock: agyLockUnprobed, offline: true},
		{name: "no presence file after exit", lock: agyLockMissing, offline: true},
		{name: "companion projects work only for a pane", lock: agyLockUnprobed, paneOnly: true, offline: true},
		{name: "exited CLI clears pane background", status: proto.StatusIdle, lock: agyLockFree, paneOnly: true, acpReport: proto.Bool(false), offline: true},
		{name: "held lock", lock: agyLockHeld},
		{name: "held lock with pane background", status: proto.StatusIdle, lock: agyLockHeld, paneOnly: true, acpReport: proto.Bool(false), withLog: true, withEnded: true, checkRead: true},
		{name: "held lock with pane background on subagent", status: proto.StatusIdle, lock: agyLockHeld, paneOnly: true, subagent: true, acpReport: proto.Bool(false)},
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
		{name: "full transcript has a newer unfinished turn", lock: agyLockFree, fullTail: `{"step_index":3,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"A new turn"}` + "\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			n, _, home := herdrNode(t)
			root := filepath.Join(home, "agy")
			t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", root)
			withAgyExitProcesses(t, c.procs, c.processErr, c.acpProcess)
			withAgyLockSweep(t, c.lock, nil)
			input, logPath := agyExitTestTranscript, ""
			if c.withLog {
				logPath = filepath.Join(root, "brain", agyTestID, ".system_generated", "tasks", "task-1.log")
				if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
					t.Fatal(err)
				}
				agyTestWrite(t, logPath, "server ready\n")
				logURI := (&url.URL{Scheme: "file", Path: filepath.ToSlash(logPath)}).String()
				input = strings.Replace(input, "Monitor a long command", `Monitor a long command\nTask logs are available at: `+logURI, 1)
			}
			if c.partial {
				input += `{"step_index":3`
			}
			transcript := agyTestFile(t, root, agyTestID, input)
			full := filepath.Join(root, "brain", agyTestID, agyFullTranscriptPath)
			if c.fullTail != "" {
				agyTestWrite(t, full, input+c.fullTail)
			}
			if c.invalid && os.Mkdir(full, 0o700) != nil {
				t.Fatal("mkdir full transcript")
			}
			h, status := newAgyCompanion(n), firstNonEmpty(c.status, proto.StatusWorking)
			tasks := []proto.BackgroundTask{{ID: agyTestID + "/task-1", Kind: "shell"}}
			wire := map[string]any{"session_id": sid, "cwd": home, "status": status, "agy_native": true, "is_subagent": c.subagent}
			if c.acpReport != nil {
				wire["agy_acp_active"] = *c.acpReport
			}
			wire[map[bool]string{false: "background", true: "agy_pane_background"}[c.paneOnly]] = tasks
			if c.withEnded {
				wire["background_ended"] = []proto.BackgroundTask{{ID: agyTestID + "/task-0", Kind: "shell", Status: proto.BackgroundTaskStatusCompleted, EndedAt: &endedAt}}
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
			wantStatus, wantCount, wantEnded := status, 1, map[bool]int{true: 1}[c.withEnded]
			if c.offline {
				wantStatus, wantCount = proto.StatusOffline, 0
			}
			got := listed(t, n)[sid]
			if got.Status != wantStatus || len(got.Background) != wantCount || len(got.BackgroundEnded()) != wantEnded {
				t.Fatalf("status=%q background=%v completed=%v, want %q with %d running and %d ended", got.Status, got.Background, got.BackgroundEnded(), wantStatus, wantCount, wantEnded)
			}
			if logPath != "" && (got.Background[0].OutputFile != logPath || got.ReadOnlyReason != proto.ReadOnlyAgyTerminal) {
				t.Fatalf("background OutputFile=%q readOnly=%q, want %q view-only", got.Background[0].OutputFile, got.ReadOnlyReason, logPath)
			}
			if c.checkRead {
				if rawRow, _, ok := n.runtimes.rowOf(sid); !ok {
					t.Fatalf("missing runtime row %s", sid)
				} else if readRow := n.agyRuntimeReadRow(h, rawRow); len(readRow.Background) != 1 || readRow.Background[0].OutputFile != logPath {
					t.Fatalf("agyRuntimeReadRow background=%+v, want log %s", readRow.Background, logPath)
				} else if rawRow.Status = proto.StatusOffline; n.agyRuntimeReadRow(h, rawRow).Background != nil {
					t.Fatal("stopped row attached pane background")
				}
			}
			if raw, err := os.ReadFile(transcript); err != nil || string(raw) != input {
				t.Fatalf("transcript changed, read error=%v", err)
			}
		})
	}
}
