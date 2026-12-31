package node

import (
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestHerdrTabRecordOnMove pins the named tab mark: the same window's first move writes once, re-entry writes nothing,
// another pane and a missing record write nothing.
func TestHerdrTabRecordOnMove(t *testing.T) {
	pane := herdr.QualifyID("work", "w1:p1")

	s := newRecords()
	var calls int
	recordtest.OnSave(s, func(string, recordtest.Row) { calls++ })
	recordtest.Set(s, sidA, recordtest.Row{Launcher: "claude", Pane: pane})
	s.MarkHerdrTab(sidA, pane)
	if calls != 1 {
		t.Fatalf("first mark wrote %d times, want 1", calls)
	}
	s.MarkHerdrTab(sidA, pane)
	if calls != 1 {
		t.Fatalf("re-entry wrote %d times, want 0 more", calls-1)
	}
	s.MarkHerdrTab(sidA, "w1:p2")
	s.MarkHerdrTab(sidB, pane)
	if calls != 1 {
		t.Fatalf("other pane or missing row wrote %d times, want 0 more", calls-1)
	}

	n, _, home := herdrNode(t)
	recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "claude", Cwd: home, PersonaTab: true, Pane: pane})
	recordtest.Put(n.state, sidB, recordtest.Row{Launcher: "claude", Cwd: home, Pane: pane})
	var moved int
	recordtest.OnSave(n.state, func(id string, v recordtest.Row) {
		if id == sidB && v.PersonaTab {
			moved++
		}
	})
	hh := n.hosts.Get(host.Herdr).(*herdrHost)
	n.updatePersonaTabOnSessionMove(t.Context(), hh, pane, sidA, sidB)
	if moved != 1 {
		t.Fatalf("the move wrote the new id %d times, want 1", moved)
	}
	n.updatePersonaTabOnSessionMove(t.Context(), hh, pane, sidA, sidB)
	if moved != 1 {
		t.Fatalf("the re-entrant move wrote %d times, want 0 more", moved-1)
	}
}

// shellPane is a herdr pane entry with no agent in it, marked as Persona's for session (none when "").
func shellPane(pane, tab, ws, cwd, session string) map[string]any {
	p := map[string]any{"pane_id": pane, "tab_id": tab, "workspace_id": ws, "cwd": cwd}
	if session != "" {
		p["tokens"] = map[string]any{personaTabToken: session}
	}
	return p
}

// withStop shortens session.stop's rounds and wait for a test.
func withStop(t *testing.T, rounds int, wait time.Duration) {
	t.Helper()
	r, w := stopRounds, stopWait
	stopRounds, stopWait = rounds, wait
	t.Cleanup(func() { stopRounds, stopWait = r, w })
}

// quitsOn makes herdr's snapshot lose agent once Ctrl+C has been pressed twice in its pane, as claude exiting to its
// shell does: the pane stays, holding the shell (marked as Persona's for the session).
func quitsOn(f *fakeHerdr, pane, session string, still []any, gone map[string]any, processExited ...func()) {
	var mu sync.Mutex
	presses := 0
	f.after(func(c herdrCall) {
		if c.Method != "pane.send_keys" || str(c.Params["pane_id"]) != pane {
			return
		}
		mu.Lock()
		presses++
		n := presses
		mu.Unlock()
		if n == 2 {
			for _, exit := range processExited {
				exit()
			}
			f.reply("session.snapshot", snapshot(nil, nil, still, []any{gone}))
		}
	})
}

// closesNothing fails when a trace has herdr close a tab or a pane.
func closesNothing(t *testing.T, f *fakeHerdr) {
	t.Helper()
	if got := f.trace("tab.close", "pane.close"); len(got) != 0 {
		t.Errorf("closed the agent's terminal: %q", got)
	}
}

// session.stop quits a running agent with Ctrl+C twice and keeps its tab: the pane stays with the shell the agent
// ran in (#4754). A working agent is stopped too (a cancelled task's), unless retire asks for a still one only.
func TestHerdrStopKeepsTheTerminal(t *testing.T) {
	n, f, home := herdrNode(t)
	cwd := mkdir(t, filepath.Join(home, "proj"))
	writeTranscript(t, home, cwd, sidA, time.Now().Add(-time.Hour), `{"type":"user","cwd":"`+cwd+`","message":{"role":"user","content":"hi"},"uuid":"u1"}`)
	recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "cc", Cwd: cwd})
	working := claudeAgent(sidA, proto.StatusWorking, "w1:p1", "w1:t1", "w1", cwd, "")
	f.reply("session.snapshot", snapshot(nil, nil, []any{working}, nil))
	listSessions(t, n)
	waitCalls(t, f, "pane.report_agent_session", 1)
	f.reset()

	_, err := request(t, n, "session.stop", map[string]any{"session_id": sidA, "retire": true})
	if code, _ := refusalOf(t, err); code != notRetirable {
		t.Fatalf("retire stopped a working agent: %v", err)
	}
	quitsOn(f, "w1:p1", sidA, nil, shellPane("w1:p1", "w1:t1", "w1", cwd, sidA))
	res, err := request(t, n, "session.stop", map[string]any{"session_id": sidA})
	if err != nil || res["stopped"] != true {
		t.Fatalf("stop = %v, %v", res, err)
	}
	if got := f.trace("pane.send_keys"); len(got) != 2 {
		t.Errorf("keys %q", got)
	}
	closesNothing(t, f)
	if st, _ := recordtest.Get(n.state, sidA); st.Launcher != "cc" || st.Cwd != cwd {
		t.Errorf("state after stop = %+v", st)
	}

	res, err = request(t, n, "session.stop", map[string]any{"session_id": sidA})
	if err != nil || res["stopped"] != false {
		t.Fatalf("not running: %v, %v", res, err)
	}
}

// An agent that does not leave its pane is refused as not_stopped after the rounds; its pane is never closed to make
// it go.
func TestHerdrStopNeverClosesAnAgentThatStays(t *testing.T) {
	withStop(t, 2, 300*time.Millisecond)
	n, f, home := herdrNode(t)
	cwd := mkdir(t, filepath.Join(home, "proj"))
	writeTranscript(t, home, cwd, sidA, time.Now().Add(-time.Hour), `{"type":"user","cwd":"`+cwd+`","message":{"role":"user","content":"hi"},"uuid":"u1"}`)
	f.reply("session.snapshot", snapshot(nil, nil, []any{claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", cwd, "")}, nil))
	listSessions(t, n)
	f.reset()

	_, err := request(t, n, "session.stop", map[string]any{"session_id": sidA})
	if code, _ := refusalOf(t, err); code != notStopped {
		t.Fatalf("stop = %v", err)
	}
	if got := f.trace("pane.send_keys"); len(got) != 4 {
		t.Errorf("keys %q, want two rounds of Ctrl+C twice", got)
	}
	closesNothing(t, f)
}

// /exit (or /quit) sent to a running agent stops it as session.stop does, its tab kept, instead of typing it in; sent
// to an agent that is not running it does nothing (no tab is opened to resume it).
func TestHerdrSendExitStopsTheAgent(t *testing.T) {
	n, f, home := herdrNode(t)
	cwd := mkdir(t, filepath.Join(home, "proj"))
	writeTranscript(t, home, cwd, sidA, time.Now().Add(-time.Hour), `{"type":"user","cwd":"`+cwd+`","message":{"role":"user","content":"hi"},"uuid":"u1"}`)
	writeTranscript(t, home, cwd, sidB, time.Now().Add(-time.Hour), `{"type":"user","cwd":"`+cwd+`","message":{"role":"user","content":"hi"},"uuid":"u1"}`)
	recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "cc", Cwd: cwd})
	recordtest.Put(n.state, sidB, recordtest.Row{Launcher: "cc", Cwd: cwd})
	f.reply("session.snapshot", snapshot(nil, nil, []any{
		claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", cwd, ""),
	}, nil))
	listSessions(t, n)
	waitCalls(t, f, "pane.report_agent_session", 1)
	f.reset()
	quitsOn(f, "w1:p1", sidA, nil, shellPane("w1:p1", "w1:t1", "w1", cwd, sidA))

	if _, err := request(t, n, "session.send", map[string]any{"session_id": sidA, "text": " /exit\n"}); err != nil {
		t.Fatal(err)
	}
	assertTrace(t, withoutAgentReports(f.trace("pane.send_keys", "pane.send_input", "agent.prompt", "pane.send_text", "tab.close", "pane.close")), []string{
		sendKeys("w1:p1", "ctrl+c"), sendKeys("w1:p1", "ctrl+c"),
	})

	f.reset()
	if _, err := request(t, n, "session.send", map[string]any{"session_id": sidB, "text": "/quit"}); err != nil {
		t.Fatal(err)
	}
	if got := f.trace("tab.create", "workspace.create", "pane.send_input", "agent.prompt"); len(got) != 0 {
		t.Errorf("an agent that is not running was resumed to quit: %q", got)
	}
}

// Nothing closes a Persona tab left with only its shell any more (#4754): the ten-minute sweep of #851 is gone, so a
// node that serves for a while never closes one.
func TestPersonaTabsLeftWithAShellStay(t *testing.T) {
	n, f, home := herdrNode(t)
	cwd := mkdir(t, filepath.Join(home, "proj"))
	recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "cc", Cwd: cwd})
	f.reply("session.snapshot", snapshot(nil, nil, nil, []any{shellPane("w1:p1", "w1:t1", "w1", cwd, sidA)}))
	f.setScreen("w1:p1", "$ \nResume this session with: claude --resume "+sidA+"\n$ ")
	listSessions(t, n)
	if err := n.refreshHosts(t.Context()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond) // sleep-ok: an asynchronous close would show by then; nothing signals that none comes
	closesNothing(t, f)
}

// "Archive and close", which the user pressed, still closes the agent's terminal: session.retire with close_terminal
// stops it the same way and closes its tab (as Close does), after the same checks.
func TestHerdrArchiveAndCloseClosesTheTerminal(t *testing.T) {
	n, f, home := herdrNode(t)
	cwd := mkdir(t, filepath.Join(home, "proj"))
	writeTranscript(t, home, cwd, sidA, time.Now().Add(-time.Hour), `{"type":"user","cwd":"`+cwd+`","message":{"role":"user","content":"hi"},"uuid":"u1"}`)
	f.reply("session.snapshot", snapshot(nil, nil, []any{
		claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", cwd, ""),
		claudeAgent(sidB, proto.StatusWorking, "w1:p2", "w1:t2", "w1", cwd, ""),
	}, nil))
	listSessions(t, n)
	f.reset()

	_, err := request(t, n, "session.retire", map[string]any{"session_id": sidB, "close_terminal": true})
	if code, _ := refusalOf(t, err); code != notRetirable {
		t.Fatalf("closed a working agent: %v", err)
	}
	res, err := request(t, n, "session.retire", map[string]any{"session_id": sidA, "close_terminal": true})
	if err != nil || res["closed"] != true {
		t.Fatalf("retire = %v, %v", res, err)
	}
	assertTrace(t, withoutAgentReports(f.trace("pane.send_keys", "pane.list", "tab.close")), []string{
		sendKeys("w1:p1", "ctrl+c"), sendKeys("w1:p1", "ctrl+c"),
		call("pane.list", map[string]any{"workspace_id": "w1"}),
		call("tab.close", map[string]any{"tab_id": "w1:t1"}),
	})
}
