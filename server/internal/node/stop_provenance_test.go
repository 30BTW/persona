package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/remotedriver"
	"github.com/nwverse/persona/server/internal/node/resident/listpush"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

func provenanceHerdr(n *Node) {
	n.eng.name = proto.EngineHerdr
	n.eng.set = &proto.EngineChoice{Hosts: []string{proto.EngineHerdr}, Default: proto.EngineHerdr}
}

func TestStopRPCPersistsItsProvenance(t *testing.T) {
	t.Run("gateway", testGatewayStoppedProvenance)
	for _, tc := range []struct {
		name, method string
		params       map[string]any
		want         proto.StopCause
	}{
		{"idle", "session.stop", map[string]any{"retire": true, "stop_cause": proto.StopIdle}, proto.StopIdle},
		{"completed", "session.stop", map[string]any{"retire": true, "stop_cause": proto.StopTaskCompleted}, proto.StopTaskCompleted},
		{"user stop", "session.stop", map[string]any{}, proto.StopUser},
		{"user close", "session.close", map[string]any{}, proto.StopUser},
		{"archive and close", "session.retire", map[string]any{"close_terminal": true}, proto.StopUser},
		{"old retire has no provenance", "session.retire", map[string]any{}, proto.StopUnknown},
		{"confirmed maintenance stop", "session.stop", map[string]any{"retire": true, "stop_cause": proto.StopRestart}, proto.StopRestart},
		{"supervision timeout stop", "session.stop", map[string]any{"stop_cause": proto.StopTimeout}, proto.StopTimeout},
		{"non-retire stop ignores idle cause", "session.stop", map[string]any{"stop_cause": proto.StopIdle}, proto.StopUser},
		{"close terminal ignores timeout cause", "session.retire", map[string]any{"close_terminal": true, "stop_cause": proto.StopTimeout}, proto.StopUser},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, home := herdrNode(t)
			provenanceHerdr(n)
			withStop(t, 1, 50*time.Millisecond)
			cwd := mkdir(t, filepath.Join(home, "project"))
			recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "claude", Cwd: cwd, Pane: "w1:p1", AppMode: "plan",
				StartedAt: time.Now().Add(-time.Hour)})
			status := proto.StatusIdle
			if tc.name == "supervision timeout stop" {
				status = proto.StatusWorking
			}
			seedLiveAgent(n, sidA, host.Agent{Agent: "claude", PaneID: "w1:p1", TabID: "w1:t1",
				WorkspaceID: "w1", AgentStatus: status})
			quitsOn(f, "w1:p1", sidA, nil, shellPane("w1:p1", "w1:t1", "w1", cwd, sidA))
			tc.params["session_id"] = sidA
			if _, err := request(t, n, tc.method, tc.params); err != nil {
				t.Fatal(err)
			}
			st, _ := recordtest.Get(n.state, sidA)
			if st.StopCause != tc.want || st.AppMode != "plan" || st.Launcher != "claude" {
				t.Fatalf("stop lost its provenance or launch constraints: %+v", st)
			}
			if tc.want == proto.StopTimeout {
				if err := n.supervisorResumeAllowed(sidA, "", ""); err != nil {
					t.Fatalf("supervisor resume refused after timeout stop: %v", err)
				}
			}
		})
	}
}

func TestStopChangesNeedDurableProvenanceBeforeTouchingTerminal(t *testing.T) {
	for _, tc := range []struct {
		name, method, failure string
	}{
		{"saved user close", "session.close", ""},
		{"user close store failed", "session.close", "stale"},
		{"resume consume store failed", "session.start", "stale"},
		{"missing row", "session.stop", "missing"},
		{"same cause older timestamp", "session.stop", "timestamp"},
		{"same cause newer local version", "session.stop", "version"},
		{"concurrent running observation", "session.stop", "running"},
		{"read failed", "session.stop", "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, home := herdrNode(t)
			provenanceHerdr(n)
			n.claudeStart, n.claudeReady = 20*time.Millisecond, 20*time.Millisecond
			cwd := mkdir(t, filepath.Join(home, "project"))
			initial := recordtest.Row{Launcher: "claude", Cwd: cwd, Pane: "w1:p1", StopCause: proto.StopIdle, StopCauseAt: 1}
			recordtest.Put(n.state, sidA, initial)
			seedLiveAgent(n, sidA, host.Agent{Agent: "claude", PaneID: "w1:p1", TabID: "w1:t1", WorkspaceID: "w1"})
			var logs strings.Builder
			n.logger = log.New(&logs, "", 0)
			var mu sync.Mutex
			saved := initial
			n.peer = cursorACPTestPeerPair(t, func(_ context.Context, method string, params json.RawMessage) (any, error) {
				var q map[string]string
				_ = json.Unmarshal(params, &q)
				mu.Lock()
				row := saved
				mu.Unlock()
				if method != "state.load" || q["stop_session_id"] != sidA || tc.failure == "missing" {
					return nil, nil // old start outside the bulk window
				}
				switch tc.failure {
				case "timestamp":
					row.StopCauseAt--
				case "version":
					cause, at, _ := n.state.StopStamp(sidA)
					n.state.Stopped(sidA, cause)
					row.StopCause, row.StopCauseAt = cause, at
				case "running":
					n.recordRunning(sidA)
				case "error":
					return nil, errors.New("store unavailable")
				}
				return map[string]any{"sessions": map[string]recordtest.Row{sidA: row}}, nil
			}, func(event string, data json.RawMessage) {
				if event == "state.put" && tc.failure != "stale" {
					var put struct {
						State recordtest.Row `json:"state"`
					}
					if err := json.Unmarshal(data, &put); err != nil {
						t.Error(err)
					}
					mu.Lock()
					saved = put.State
					mu.Unlock()
				}
			})
			n.state.Connect(n.persistState, nil)
			f.reset()
			params := map[string]any{"session_id": sidA}
			if tc.method == "session.start" {
				deleteLiveAgent(n, sidA)
				params = map[string]any{"resume_session_id": sidA, "resume_automatic": true}
			}
			_, err := request(t, n, tc.method, params)
			if tc.failure != "" {
				if !strings.Contains(logs.String(), "stop_not_saved err=") || !strings.Contains(logs.String(), "want=") {
					t.Errorf("missing stop diagnostic: %s", logs.String())
				}
				if code, _ := refusalOf(t, err); code != "stop_not_saved" {
					t.Fatalf("unexpected persistence failure: %v", err)
				}
				if len(f.trace("pane.send_input", "pane.send_key", "pane.close", "tab.close", "tab.create")) != 0 {
					t.Fatal("failed provenance write still touched the terminal")
				}
			} else if err != nil || len(f.trace("tab.close", "pane.close")) != 1 {
				t.Fatalf("saved user stop did not close the terminal: %v", err)
			}
		})
	}
}

func TestUserCloseEntryPointsHoldRecoveryLock(t *testing.T) {
	for _, action := range []string{"session.close", "panes.close", "session.retire"} {
		t.Run(action, func(t *testing.T) {
			n, _, cwd := actionNode(t)
			provenanceHerdr(n)
			recordtest.Put(n.state, actionSession, recordtest.Row{Launcher: "claude", Cwd: cwd, Pane: "w1:p1", StopCause: proto.StopIdle})
			observed := false
			recordtest.OnSave(n.state, func(id string, st recordtest.Row) {
				if id != actionSession || st.StopCause != proto.StopUser {
					return
				}
				observed = true
				if release, free := n.execution().Recovery().TryTake(id); free {
					release()
					t.Error("user closure did not serialize with guarded recovery")
				}
			})
			if _, err := request(t, n, action, map[string]any{
				"session_id": actionSession, "pane": "w1:p1", "close_terminal": true,
			}); err != nil {
				t.Fatal(err)
			}
			if !observed {
				t.Fatal("user closure did not record its stop cause")
			}
		})
	}
}

func TestUnconfirmedAutomaticStopDoesNotGrantRecovery(t *testing.T) {
	n, f, home := herdrNode(t)
	provenanceHerdr(n)
	withStop(t, 1, 20*time.Millisecond)
	cwd := mkdir(t, filepath.Join(home, "project"))
	recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "claude", Cwd: cwd, Pane: "w1:p1", StopCause: proto.StopIdle})
	seedLiveAgent(n, sidA, host.Agent{Agent: "claude", PaneID: "w1:p1", TabID: "w1:t1",
		WorkspaceID: "w1", AgentStatus: proto.StatusIdle})
	f.reply("session.snapshot", snapshot(nil, nil, []any{
		claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", cwd, ""),
	}, nil))
	_, err := request(t, n, "session.stop", map[string]any{
		"session_id": sidA, "retire": true, "stop_cause": proto.StopIdle,
	})
	if err == nil {
		t.Fatal("scripted Agent unexpectedly stopped")
	}
	if code, _ := refusalOf(t, err); code != notStopped {
		t.Fatalf("unexpected stop failure: %v", err)
	}
	if n.stopCause(sidA) != proto.StopUnknown {
		t.Fatalf("unconfirmed stop retained authorization: %s", n.stopCause(sidA))
	}
	closesNothing(t, f)
}

func TestRestartStatusDoesNotAuthorizeUnknownStopCause(t *testing.T) {
	for _, tc := range []struct {
		cause  proto.StopCause
		status string
	}{
		{proto.StopUnknown, proto.StatusInterrupted},
		{proto.StopUser, proto.StatusOffline},
		{proto.StopIdle, proto.StatusOffline},
		{proto.StopTimeout, proto.StatusOffline},
		{proto.StopRestart, proto.StatusInterrupted},
		{proto.StopCause("future"), proto.StatusInterrupted},
	} {
		t.Run(tc.cause.String(), func(t *testing.T) {
			n, _, home := herdrNode(t)
			provenanceHerdr(n)
			cwd := mkdir(t, filepath.Join(home, "project"))
			recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "claude", Cwd: cwd, Pane: "w1:p1", AppMode: "plan",
				StartedAt: n.boot.node.Add(-time.Hour), StopCause: tc.cause})
			writeTranscript(t, home, cwd, sidA, time.Now().Add(-time.Hour), `{"type":"user","cwd":"`+cwd+`","message":{"role":"user","content":"hi"},"uuid":"u1"}`,
				`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"`+strings.Repeat("done ", 600)+`"}]},"uuid":"a1","parentUuid":"u1"}`)
			r := byID(listSessions(t, n))[sidA] // herdr answers this list: the pane is gone (#25955)
			if r.Status != tc.status || r.Capabilities == nil || r.Capabilities.StopCause != tc.cause {
				t.Fatalf("status=%q want %q; capabilities=%+v", r.Status, tc.status, r.Capabilities)
			} // and the marks an automatic update's idle wait reads on it (devices/deploy_idle.go stoppedInTerminal, #39198)
			if c := r.Capabilities; r.State+r.PaneID+r.SourceKind+r.Host != "" || !c.Read || !c.Terminal || c.Send || c.Interrupt || c.Approve || c.Attach {
				t.Fatalf("the update's wait cannot tell it stopped: state=%q pane=%q source=%q host=%q %+v", r.State, r.PaneID, r.SourceKind, r.Host, c)
			}
			if st, _ := recordtest.Get(n.state, sidA); st.StopCause != tc.cause || st.AppMode != "plan" {
				t.Fatalf("restart classification changed authorization: %+v", st)
			}
		})
	}
}

func TestRunningObservationRevokesOldResumeEligibility(t *testing.T) {
	n, _, _ := herdrNode(t)
	for _, cause := range []proto.StopCause{proto.StopIdle, proto.StopTaskCompleted, proto.StopRestart, proto.StopUser} {
		recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "claude", Cwd: "/work/project", AppMode: "plan", StopCause: cause})
		n.observedRunning(sidA)
		st, _ := recordtest.Get(n.state, sidA)
		if st.StopCause != proto.StopUnknown || st.AppMode != "plan" {
			t.Fatalf("running observation left stale eligibility: %+v", st)
		}
	}
}

func TestRunningObservationCannotEraseAnInFlightUserClose(t *testing.T) {
	n, _, _ := herdrNode(t)
	recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "claude", Cwd: "/work/project", StopCause: proto.StopUser})
	release := n.execution().Recovery().Take(sidA)
	n.observedRunning(sidA)
	cause := n.stopCause(sidA)
	release()
	if cause != proto.StopUser {
		t.Fatal("the still-visible process erased the user's close intent")
	}
}

func TestAcceptedAssistantInputKeepsNewerStop(t *testing.T) {
	n, _, _ := herdrNode(t)
	recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "claude"})
	n.state.Stopped(sidA, proto.StopExit)
	before, _ := recordtest.Get(n.state, sidA)
	n.state.Stopped(sidA, proto.StopUser)
	stopped, _ := recordtest.Get(n.state, sidA)

	before.AppMode = "plan"
	recordtest.Put(n.state, sidA, before)
	n.state.AcceptInput(sidA, before.StopCauseAt, false, "")
	after, _ := recordtest.Get(n.state, sidA)
	if after.StopCause != proto.StopUser || after.StopCauseAt != stopped.StopCauseAt || after.AppMode != "plan" {
		t.Fatalf("accepting the input lost the newer Stop or its updated mode: %+v", after)
	}

	// What an input settles is one write: after half of it a restart would send the held message again.
	cut := &assistantwire.RewindCut{From: "from", Last: "last", Keep: true}
	after.PendingRewindAnchor, after.PendingRewindCutUUID, after.PendingRewindCut = "anchor", "from", cut
	after.RewindHeld = []assistantwire.RewindHeld{{ID: "in"}, {ID: "behind"}}
	recordtest.Put(n.state, sidA, after)
	var puts []recordtest.Row
	recordtest.OnSave(n.state, func(_ string, v recordtest.Row) { puts = append(puts, v) })
	n.state.AcceptInput(sidA, after.StopCauseAt, true, "in")
	n.state.AcceptInput(sidA, after.StopCauseAt, false, "in") // settled already
	if len(puts) != 1 || puts[0].StopCause != proto.StopUnknown || puts[0].StopCauseAt <= after.StopCauseAt || puts[0].PendingRewindAnchor != "" ||
		puts[0].PendingRewindCut != nil || !slices.Equal(puts[0].RewindCuts, []assistantwire.RewindCut{*cut}) || len(puts[0].RewindHeld) != 1 || puts[0].RewindHeld[0].ID != "behind" {
		t.Fatalf("accepting a held message after a rewind wrote %+v", puts)
	}
}

func TestGuardedResumeRejectsStaleRowsAndPermissionOverrides(t *testing.T) {
	for _, tc := range []struct {
		name     string
		cause    proto.StopCause
		mode     string
		launcher string
	}{
		{"user stopped", proto.StopUser, "", ""},
		{"exit", proto.StopExit, "", ""},
		{"future cause", proto.StopCause("future"), "", ""},
		{"permission override", proto.StopIdle, "bypassPermissions", ""},
		{"launcher override", proto.StopIdle, "", "another-launcher"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, _ := keptAgent(t)
			provenanceHerdr(n)
			n.claudeStart, n.claudeReady = 20*time.Millisecond, 20*time.Millisecond
			n.state.Stopped(sidA, tc.cause)
			_, err := request(t, n, "session.start", map[string]any{
				"resume_session_id": sidA, "resume_automatic": true, "prompt": "Continue the assigned task",
				"permission_mode": tc.mode, "launcher": tc.launcher,
			})
			if err == nil {
				t.Fatal("guarded resume succeeded")
			}
			if code, _ := refusalOf(t, err); code != "resume_not_allowed" {
				t.Fatalf("unexpected refusal: %v", err)
			}
			if calls := f.trace("pane.send_input", "tab.create", "workspace.create"); len(calls) != 0 {
				t.Fatalf("a refused resume touched the terminal: %v", calls)
			}
		})
	}

	t.Run("owner closed after the assistant listed the row", func(t *testing.T) {
		n, f, _ := keptAgent(t)
		provenanceHerdr(n)
		n.claudeStart, n.claudeReady = 20*time.Millisecond, 20*time.Millisecond
		recordtest.Edit(n.state, sidA, func(st *recordtest.Row) bool { st.Pane = "w1:p1"; return true })
		n.state.Stopped(sidA, proto.StopIdle)
		cached := proto.Session{SessionID: sidA, Agent: "claude", Host: proto.EngineHerdr, Status: proto.StatusOffline,
			Capabilities: &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: n.stopCause(sidA)}}
		if err := n.close(t.Context(), sidA); err != nil {
			t.Fatal(err)
		}
		f.reset()
		_, err := request(t, n, "session.start", map[string]any{
			"resume_session_id": sidA, "resume_automatic": true, "prompt": "Continue",
		})
		if err == nil {
			t.Fatal("a cached eligible row undid the user's close")
		}
		if code, _ := refusalOf(t, err); code != "resume_not_allowed" || cached.Capabilities.StopCause != proto.StopIdle {
			t.Fatalf("did not independently recheck node state: %v", err)
		}
		if len(f.trace("pane.send_input", "tab.create")) != 0 {
			t.Fatal("stale resume reached the terminal")
		}
	})
}

func TestClosingStoppedTerminalsRecordsUserIntent(t *testing.T) {
	for _, action := range []string{"pane", "finished terminals", "exit"} {
		t.Run(action, func(t *testing.T) {
			n, _, _ := keptAgent(t)
			provenanceHerdr(n)
			n.state.Stopped(sidA, proto.StopIdle)
			switch action {
			case "pane":
				if err := n.closePane(t.Context(), "w1:p1"); err != nil {
					t.Fatal(err)
				}
			case "finished terminals":
				if _, err := request(t, n, "panes.close_finished", map[string]any{"preview": true}); err != nil {
					t.Fatal(err)
				}
				if n.stopCause(sidA) != proto.StopIdle {
					t.Fatal("preview changed stop provenance")
				}
				if _, err := request(t, n, "panes.close_finished", map[string]any{"panes": "w1:p1"}); err != nil {
					t.Fatal(err)
				}
			case "exit":
				if err := n.exitAgent(t.Context(), sidA); err != nil {
					t.Fatal(err)
				}
			}
			want := proto.StopUser
			if action == "exit" {
				want = proto.StopExit // the Agent was told to quit: an end of its session, never resume-eligible (#10355)
			}
			if got := n.stopCause(sidA); got != want || got.AllowsSupervisorResume() {
				t.Fatalf("user closure: stop cause %s, want %s", got, want)
			}
		})
	}
}

func TestOwnerResumeStillUsesItsExplicitPathAfterUserStop(t *testing.T) {
	n, f, _ := keptAgent(t)
	provenanceHerdr(n)
	n.state.Stopped(sidA, proto.StopUser)
	n.claudeStart, n.claudeReady = 20*time.Millisecond, 20*time.Millisecond
	// The scripted shell does not launch Claude; reaching its resume command is the boundary under test.
	_, _ = request(t, n, "session.start", map[string]any{"resume_session_id": sidA})
	var command string
	for _, call := range f.calls() {
		if call.Method == "pane.send_input" {
			command += str(call.Params["text"])
		}
	}
	if !strings.Contains(command, "--resume "+sidA) {
		t.Fatal("owner Resume did not reach the existing terminal path")
	}
}

// An Agent stopped for no recorded reason (it quit by itself, a machine restart longer than the restart window cut it
// off) is not the user's stop: the assistant's resume reaches its terminal as the owner's does (#11528).
func TestSupervisorResumesAnUnknownStop(t *testing.T) {
	n, f, _ := keptAgent(t)
	provenanceHerdr(n)
	n.state.Stopped(sidA, proto.StopUnknown)
	n.claudeStart, n.claudeReady = 20*time.Millisecond, 20*time.Millisecond
	// The scripted shell does not launch Claude; reaching its resume command is the boundary under test.
	_, err := request(t, n, "session.start", map[string]any{
		"resume_session_id": sidA, "resume_automatic": true, "prompt": "Continue the assigned task",
	})
	if re := (*rpc.Error)(nil); errors.As(err, &re) && re.Code == "resume_not_allowed" {
		t.Fatalf("an unknown stop was refused: %v", err)
	}
	var command string
	for _, call := range f.calls() {
		if call.Method == "pane.send_input" {
			command += str(call.Params["text"])
		}
	}
	if !strings.Contains(command, "--resume "+sidA) {
		t.Fatal("the assistant's resume of an unknown stop did not reach the terminal")
	}
}

// An uncertain resume holds off the assistant's next one for sessionexec.ResumeSettle, unless the Agent was seen running since or
// a stop was recorded after it; a resume that ran nothing for sure does not.
func TestResumeStartsSettle(t *testing.T) {
	n, _, _ := keptAgent(t)
	provenanceHerdr(n)
	n.uncertainResumes.BeginResume(sidA, time.Now())(errors.New("no answer"))
	n.state.Stopped(sidA, proto.StopUnknown)
	if err := n.supervisorResumeAllowed(sidA, "", ""); err == nil {
		t.Fatal("the assistant's resume went while an uncertain one was settling")
	}
	n.state.Stopped(sidA, proto.StopCompactFailed) // the resumed Agent quit while it was compacted: known since
	if err := n.supervisorResumeAllowed(sidA, "", ""); err != nil {
		t.Fatalf("a stop recorded after the resume was held off: %v", err)
	}
}

// An input that came while a stop waited for its write is before the stop, and before the stop taken back.
func TestAStopIsLaterThanWhatItWaitedFor(t *testing.T) {
	s, at := newRecords(), int64(0)
	recordtest.Set(s, sidA, recordtest.Row{Launcher: "claude"})
	for i, write := range []func(){
		func() { at, _ = s.Stopped(sidA, proto.StopUser) },
		func() { s.RestoreStopCause(sidA, proto.StopUnknown, proto.StopUser, at) },
	} {
		release := recordtest.HoldWrites(s)
		done := make(chan struct{})
		go func() { defer close(done); write() }()
		waitFor(t, "the stop to wait", func() bool { return goroutineAt("sync.Mutex.Lock", "record.(*Store).update(") })
		input := time.Now().UnixNano()
		release()
		<-done
		if st, _ := recordtest.Get(s, sidA); st.StopCauseAt < input {
			t.Fatalf("write %d is %d ns before the input", i, input-st.StopCauseAt)
		}
	}
}

func TestResumeConsumesItsPreviousStopEvenWhenStartFails(t *testing.T) {
	for _, automatic := range []bool{false, true} {
		t.Run(map[bool]string{false: "owner", true: "supervisor"}[automatic], func(t *testing.T) {
			n, f, _ := keptAgent(t)
			provenanceHerdr(n)
			n.claudeStart, n.claudeReady = 20*time.Millisecond, 20*time.Millisecond
			n.state.Stopped(sidA, proto.StopIdle)
			_, _ = request(t, n, "session.start", map[string]any{
				"resume_session_id": sidA, "resume_automatic": automatic,
			})
			if n.stopCause(sidA) != proto.StopUnknown {
				t.Fatal("a failed/uncertain start retained the previous idle stop's authorization")
			}
			f.reset()
			_, err := request(t, n, "session.start", map[string]any{
				"resume_session_id": sidA, "resume_automatic": true,
			})
			if err == nil {
				t.Fatal("an uncertain previous start was resumed automatically")
			}
			if code, _ := refusalOf(t, err); code != "resume_not_allowed" {
				t.Fatalf("unexpected refusal: %v", err)
			}
			if len(f.trace("pane.send_input", "tab.create", "workspace.create")) != 0 {
				t.Fatal("the second resume touched the terminal")
			}
		})
	}
}

func TestGuardedCodexResumeKeepsItsOriginalReadOnlyMode(t *testing.T) {
	withCodexLaunchers(t, map[string][]string{"cx": {"codex"}})
	n, f, home := herdrNode(t)
	provenanceHerdr(n)
	cwd := mkdir(t, filepath.Join(home, "project"))
	day := time.Now()
	dir := mkdir(t, filepath.Join(home, ".codex", "sessions", day.Format("2006"), day.Format("01"), day.Format("02")))
	meta, _ := json.Marshal(map[string]any{"type": "session_meta", "payload": map[string]any{"id": startThread, "cwd": cwd}})
	if err := os.WriteFile(filepath.Join(dir, "rollout-2026-11-02T10-00-00-"+startThread+".jsonl"), append(meta, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	recordtest.Put(n.state, startThread, recordtest.Row{Launcher: "cx", Cwd: cwd, Model: "gpt-7", AppMode: "plan", StopCause: proto.StopIdle})
	f.reply("workspace.list", map[string]any{"workspaces": []any{map[string]any{"workspace_id": "w1", "label": "project"}}})
	f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
	f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w1:t2"}, "root_pane": map[string]any{"pane_id": "w1:p2"}})
	var mu sync.Mutex
	var file codexStartFile
	f.after(func(c herdrCall) {
		if c.Method != "pane.send_input" {
			return
		}
		if path := codexStartFilePath(str(c.Params["text"])); path != "" {
			b, _ := os.ReadFile(path)
			mu.Lock()
			_ = json.Unmarshal(b, &file)
			mu.Unlock()
			f.reply("session.snapshot", snapshot(nil, nil, []any{agentOf("codex", "", proto.StatusWorking, "w1:p2", "w1:t2", "w1", cwd, "")}, nil))
		}
	})
	if _, err := request(t, n, "session.start", map[string]any{
		"resume_session_id": startThread, "prompt": "Continue", "resume_automatic": true,
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	args := strings.Join(file.Argv, " ")
	mu.Unlock()
	if !strings.Contains(args, strings.Join(codexCapabilitySpecFor(codexCapReadOnly).cliReadOnlyArgs(), " ")) || strings.Contains(args, "--dangerously-bypass") ||
		!strings.Contains(args, "--model gpt-7") || !strings.Contains(args, "resume "+startThread) {
		t.Fatalf("guarded resume changed the original constraints: %s", args)
	}
	if st, _ := recordtest.Get(n.state, startThread); st.AppMode != "plan" || st.Launcher != "cx" {
		t.Fatalf("stored permissions changed: %+v", st)
	}
}

func TestA2AWakeOnlyResumesTheStoppedSession(t *testing.T) {
	n, f, _ := keptAgent(t)
	provenanceHerdr(n)
	n.claudeStart, n.claudeReady = 20*time.Millisecond, 20*time.Millisecond
	n.state.Stopped(sidA, proto.StopIdle)
	// An ordinary start with these overrides would fail the automatic resume guard.
	_, err := request(t, n, "session.a2a.wake", map[string]any{
		"session_id": sidA, "text": "Continue", "launcher": "other", "permission_mode": "other",
		"resume_session_id": "different", "idempotency_key": "new", "future": true,
	})
	for _, call := range f.calls() {
		if call.Method == "pane.send_input" && strings.Contains(str(call.Params["text"]), "--resume "+sidA) {
			return
		}
	}
	t.Fatalf("wake did not reach the original session's resume command: %v", err)
}

const (
	closeCauseID       = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	closeCauseAt int64 = 1700000000000000000
	noCause            = proto.StopCause("none") // the connection or the record has no entry
)

// closeCauseNode is a node with one plugin session, and a hub that keeps a stop as PutNodeSession does.
type closeCauseNode struct {
	*Node
	h      *runtimeConn
	answer func() error // the plugin's, to the first close
	load   func() error // the hub's, to the read back of a stop
	hub    recordtest.Row
	drop   func() // the plugin's connection
}

func closeCausePeer(answer rpc.Handler) (*rpc.Peer, func()) {
	near, far := net.Pipe()
	peer, other := rpc.New("node", near), rpc.New("far", far)
	other.OnRequest = answer
	go func() { _ = other.Serve(context.Background(), far) }()
	go func() { _ = peer.Serve(context.Background(), near) }()
	return peer, func() { peer.Close(context.Canceled); _ = far.Close() }
}

func newCloseCauseNode(t rapid.TB, conn, record proto.StopCause) (*closeCauseNode, func()) {
	t.Helper()
	c := &closeCauseNode{load: func() error { return nil }}
	var asked atomic.Bool
	plugin, drop := closeCausePeer(func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == "session.close" && asked.CompareAndSwap(false, true) {
			return map[string]any{"ok": true}, c.answer()
		}
		return map[string]any{"ok": true}, nil
	})
	c.Node = &Node{state: newRecords(), runtimes: newRuntimeRegistry(), logger: log.New(io.Discard, "", 0), listPush: listpush.Coalescer{}}
	hub, dropHub := closeCausePeer(func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != "state.load" {
			return nil, nil
		}
		err := c.load()
		return map[string]any{"sessions": map[string]recordtest.Row{closeCauseID: c.hub}}, err
	})
	c.peer, c.drop = hub, drop
	recordtest.OnSave(c.state, func(_ string, v recordtest.Row) {
		if old := c.hub; old.StopCauseAt > v.StopCauseAt ||
			old.StopCauseAt == v.StopCauseAt && old.StopCause == proto.StopUser && v.StopCause != proto.StopUser {
			v.StopCause, v.StopCauseAt = old.StopCause, old.StopCauseAt
		}
		c.hub = v
	})
	c.h = c.runtimes.add(plugin)
	c.h.ready, c.h.sessionsListed, c.h.profileGen = true, true, 1
	c.h.hello.Name, c.h.hello.Caps.Close = "rt", true
	c.h.driverHello = remotedriver.NewNodeHello(plugin, "rt", "rt", "rt", false, false, false, true, false, nil, c.h.serial)
	if _, err := c.runtimes.claimAtGen(c.h, closeCauseID, false, 1); err != nil {
		t.Fatal(err)
	}
	if conn != noCause {
		c.h.setStopCause(closeCauseID, conn)
	}
	if record != noCause {
		recordtest.Put(c.state, closeCauseID, recordtest.Row{Launcher: "claude", StopCause: record, StopCauseAt: closeCauseAt})
	}
	return c, func() { drop(); dropHub() }
}

// causes are the ones on the connection and in the record. A node that starts again from the hub must have the record's.
func (c *closeCauseNode) causes(t rapid.TB) (conn, record proto.StopCause) {
	t.Helper()
	conn, ok := c.h.stopCause(closeCauseID)
	if !ok {
		conn = noCause
	}
	st, ok := recordtest.Get(c.state, closeCauseID)
	if !ok {
		return conn, noCause
	}
	again := newRecords()
	recordtest.Load(again, map[string]recordtest.Row{closeCauseID: c.hub})
	if got, _ := recordtest.Get(again, closeCauseID); got.StopCause != st.StopCause || got.StopCauseAt != st.StopCauseAt {
		t.Fatalf("the hub has %#v@%d, the record %#v@%d", got.StopCause, got.StopCauseAt, st.StopCause, st.StopCauseAt)
	}
	return conn, st.StopCause
}

func TestFailedUserCloseKeepsRecordedCause(t *testing.T) {
	c, stop := newCloseCauseNode(t, noCause, proto.StopIdle)
	defer stop()
	c.answer = func() error { return &rpc.Error{Code: "busy", Message: "not now"} }
	if closed, _, err := c.closeRuntimeWithCauseToken(t.Context(), c.h, closeCauseID, proto.StopUser); closed || rpcCode(err) != "busy" {
		t.Fatalf("close = %v, %v; want the plugin's refusal", closed, err)
	}
	if conn, got := c.causes(t); conn != noCause || got != proto.StopIdle {
		t.Fatalf("connection %#v, record %#v; want none and idle", conn, got)
	}
	if st, _ := recordtest.Get(c.state, closeCauseID); st.StopCauseAt <= closeCauseAt {
		t.Fatalf("the stop went back to version %d", st.StopCauseAt)
	}
}

func TestCloseCauseProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		record := rapid.SampledFrom([]proto.StopCause{proto.StopIdle, proto.StopUser, proto.StopExit, proto.StopUnknown, noCause}).Draw(t, "record")
		conn := rapid.SampledFrom([]proto.StopCause{proto.StopIdle, noCause, proto.StopUser, proto.StopUnknown}).Draw(t, "connection")
		as := rapid.SampledFrom([]proto.StopCause{proto.StopUser, proto.StopTaskCompleted}).Draw(t, "close as")
		outcome := rapid.SampledFrom([]string{"not saved", "refused", "dropped", "other profile", "closed"}).Draw(t, "outcome")
		meanwhile := rapid.SampledFrom([]string{"it runs", "the user closes it", "the plugin reports", "nothing"}).Draw(t, "meanwhile")
		c, stop := newCloseCauseNode(t, conn, record)
		defer stop()
		ctx, reached := context.Background(), false
		event := func() {
			reached = true
			switch meanwhile {
			case "it runs":
				c.h.clearStopCause(closeCauseID)
				c.recordRunning(closeCauseID)
			case "the user closes it":
				if _, err, _ := c.runtimeHandle(ctx, c.h, "session.close", json.RawMessage(`{"session_id":"`+closeCauseID+`"}`)); err != nil {
					t.Errorf("the other close: %v", err)
				}
			case "the plugin reports":
				c.h.setStopCause(closeCauseID, proto.StopExit)
			}
		}
		c.answer = func() error {
			event()
			switch outcome {
			case "refused":
				return &rpc.Error{Code: "busy", Message: "not now"}
			case "dropped":
				c.drop()
			}
			return nil
		}
		closeCtx := ctx
		switch outcome {
		case "not saved":
			c.load = func() error { event(); return &rpc.Error{Code: "internal", Message: "store unavailable"} }
		case "other profile":
			closeCtx = runtimeextras.WithRuntimeDispatchCtx(ctx, 2, false)
		}
		closed, _, err := c.closeRuntimeWithCauseToken(closeCtx, c.h, closeCauseID, as)
		fails := outcome == "refused" || outcome == "dropped" || outcome == "other profile" ||
			outcome == "not saved" && as == proto.StopUser && record != noCause
		if closed == fails || (err != nil) != fails {
			t.Fatalf("closed %v, %v; want failure %v", closed, err, fails)
		}
		gotConn, gotRecord := c.causes(t)
		if !fails && meanwhile != "nothing" {
			return // what a close that went through leaves then is not at issue here
		}
		wantConn, wantRecord := conn, record
		if !fails {
			wantConn, wantRecord = as, as
		} else if as != proto.StopUser && outcome != "other profile" {
			wantConn, wantRecord = proto.StopUnknown, proto.StopUnknown
		}
		if reached { // the newer one stays
			switch meanwhile {
			case "it runs":
				wantConn, wantRecord = noCause, proto.StopUnknown
			case "the user closes it":
				wantConn, wantRecord = proto.StopUser, proto.StopUser
			case "the plugin reports":
				wantConn = proto.StopExit
			}
		}
		if record == noCause {
			wantRecord = noCause // a session Persona only observes gains no record
		}
		if gotConn != wantConn || gotRecord != wantRecord {
			t.Fatalf("connection %#v, record %#v; want %#v and %#v", gotConn, gotRecord, wantConn, wantRecord)
		}
	})
}

func cursorACPTestPeerPair(t *testing.T, onReq func(context.Context, string, json.RawMessage) (any, error), onEvt func(string, json.RawMessage)) *rpc.Peer {
	t.Helper()
	serverConn, clientConn := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	srv := rpc.New("srv", serverConn)
	srv.OnRequest = onReq
	srv.OnEvent = onEvt
	cli := rpc.New("cli", clientConn)
	go func() { _ = srv.Serve(ctx, serverConn) }()
	go func() { _ = cli.Serve(ctx, clientConn) }()
	t.Cleanup(func() {
		cancel()
		_ = serverConn.Close()
		_ = clientConn.Close()
	})
	return cli
}
