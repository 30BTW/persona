package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

const restartPane = "w1:p1"

// Which stopped sessions a restart cut off, by when they started and were last seen to run, and what is recorded of it.
func TestMarkInterrupted(t *testing.T) {
	n, _ := testNode(t)
	n.boot.node = time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	before, recent, stale := n.boot.node.Add(-time.Hour), n.boot.node.Add(-3*time.Minute).Unix(), n.boot.node.Add(-4*time.Hour).Unix()
	const offline, cutOff = proto.StatusOffline, proto.StatusInterrupted
	cases := []struct {
		id        string
		st        recordtest.Row
		was, want string
		cause     proto.StopCause
	}{
		{"never seen to run", recordtest.Row{Pane: "p", StartedAt: before}, offline, cutOff, proto.StopUnknown},
		{"ended on its own", recordtest.Row{Pane: "p", StartedAt: n.boot.node.Add(time.Hour)}, offline, offline, proto.StopUnknown},
		{"no pane", recordtest.Row{StartedAt: before}, offline, offline, proto.StopUnknown},
		{"still running", recordtest.Row{Pane: "p", StartedAt: before}, offline, offline, proto.StopUnknown},
		{"working", recordtest.Row{Pane: "p", StartedAt: before}, proto.StatusWorking, proto.StatusWorking, proto.StopUnknown},
		{"blocked, no record", recordtest.Row{}, proto.StatusBlocked, proto.StatusBlocked, proto.StopUnknown},
		{"no record", recordtest.Row{}, offline, offline, proto.StopUnknown},
		{"ran until the restart", recordtest.Row{Pane: "p", StartedAt: before, RanAt: recent}, offline, cutOff, proto.StopRestart},
		{"cut off, recorded", recordtest.Row{Pane: "p", StartedAt: before, RanAt: recent, StopCause: proto.StopRestart}, offline, cutOff, proto.StopRestart},
		{"ran long before", recordtest.Row{Pane: "p", StartedAt: before, RanAt: stale}, offline, offline, proto.StopUnknown},
		{"an earlier restart", recordtest.Row{Pane: "p", StartedAt: before, RanAt: stale, StopCause: proto.StopRestart}, offline, offline, proto.StopRestart},
	}
	for _, cause := range []proto.StopCause{proto.StopTaskCompleted, proto.StopExit, proto.StopIdle, proto.StopUser, proto.StopTimeout} {
		cases = append(cases, cases[0])
		c := &cases[len(cases)-1]
		c.id, c.st.RanAt, c.st.StopCause, c.want, c.cause = "clean stop "+string(cause), recent, cause, offline, cause
	}
	rows := make([]proto.Session, len(cases))
	for i, tc := range cases {
		if rows[i] = (proto.Session{SessionID: tc.id, Status: tc.was, Assistant: tc.id == "cut off, recorded"}); !strings.Contains(tc.id, "no record") {
			recordtest.Set(n.state, tc.id, tc.st)
		}
	}
	n.markInterruptedIn(rows, map[string]bool{"still running": true}, nil)
	for i, tc := range cases {
		if got := n.stopCause(tc.id); rows[i].Status != tc.want || got != tc.cause || rows[i].RestartGone() != (tc.want == cutOff) {
			t.Errorf("%s: status %q, stop cause %q, restart_gone %v, want %q, %q, %v", tc.id, rows[i].Status, got, rows[i].RestartGone(), tc.want, tc.cause, tc.want == cutOff)
		}
	}
}

func TestRestartIsRecordedFromTheHubsCopy(t *testing.T) {
	old, _ := testNode(t)
	recordtest.Set(old.state, "cut-off", recordtest.Row{Launcher: "claude", Cwd: "/work", Pane: "w1:p1", StartedAt: time.Now().Add(-2 * time.Hour)})
	old.recordRunning("cut-off")
	sent, _ := recordtest.Get(old.state, "cut-off")
	var kept map[string]db.NodeSession
	var loaded map[string]recordtest.Row
	raw, err := json.Marshal(map[string]recordtest.Row{"cut-off": sent})
	mustNoErr(t, errors.Join(err, json.Unmarshal(raw, &kept)))
	raw, err = json.Marshal(kept)
	mustNoErr(t, errors.Join(err, json.Unmarshal(raw, &loaded)))
	n, _ := testNode(t)
	n.boot.node = time.Unix(sent.RanAt, 0).Add(2 * time.Minute)
	recordtest.Load(n.state, loaded)
	rows := []proto.Session{{SessionID: "cut-off", Status: proto.StatusOffline}}
	n.markInterruptedIn(rows, nil, nil)
	if rows[0].Status != proto.StatusInterrupted || n.stopCause("cut-off") != proto.StopRestart {
		t.Fatalf("after the hub's copy: status %s, cause %q (ran_at %d)", rows[0].Status, n.stopCause("cut-off"), loaded["cut-off"].RanAt)
	}
}

func TestRecordRunningKeepsRanAt(t *testing.T) {
	n, _ := testNode(t)
	old, first := time.Now().Add(-time.Hour).Unix(), int64(0)
	recordtest.Set(n.state, "s", recordtest.Row{Pane: "p", RanAt: old, StopCause: proto.StopRestart})
	for _, again := range []func(){func() {}, func() { n.recordRunning("s") }, func() { recordtest.Put(n.state, "s", recordtest.Row{Pane: "p"}) }} {
		n.recordRunning("s")
		again() // within ranAtEvery, or a put that says nothing of it
		st, _ := recordtest.Get(n.state, "s")
		if first = cmp.Or(first, st.RanAt); st.RanAt <= old || st.RanAt != first || st.StopCause != proto.StopUnknown {
			t.Fatalf("after running: %+v, first %d", st, first)
		}
	}
}

func TestNoteResumeFailed(t *testing.T) {
	n, _ := testNode(t)
	for id, err := range map[string]error{
		"gone":  refusal(codexResumeRefused, "Codex could not find its session", nil),
		"fine":  nil,
		"maybe": modelswitch.UnconfirmedStart(errors.New("no answer from the pane")),
		"kept":  withKeptTab(refusal(proto.CodeAgentStartStalled, "stalled", nil), "w1:p1", time.Now()),
		"late":  context.DeadlineExceeded,
		"plain": errors.New("claude did not come up"),
	} {
		recordtest.Set(n.state, id, recordtest.Row{Pane: "p"})
		n.noteResumeFailed(id, err)
		if got := n.stopCause(id); id == "gone" && got != proto.StopResumeFailed || id != "gone" && got != proto.StopUnknown {
			t.Errorf("%s: %q", id, got)
		}
	}
}

func restartedNode(t *testing.T) (*Node, *fakeHerdr, string) {
	t.Helper()
	n, f, home := herdrNode(t)
	n.boot.node = time.Now().UTC()
	recordtest.Set(n.state, sidA, recordtest.Row{Launcher: "claude", Cwd: home, Pane: restartPane,
		StartedAt: n.boot.node.Add(-2 * time.Hour), RanAt: n.boot.node.Add(-time.Minute).Unix()})
	bgTranscript(t, home, home, sidA, "deploy")
	return n, f, home
}

func herdrSilent(f *fakeHerdr) {
	for _, method := range []string{"session.snapshot", "agent.list"} {
		f.reply(method, herdrFail{Code: "unavailable", Message: "not ready"})
	}
}

func herdrShows(f *fakeHerdr, home string, detected bool) {
	var agents []any
	if detected {
		agents = []any{claudeAgent(sidA, proto.StatusWorking, restartPane, "w1:t1", "w1", home, "deploy")}
	}
	f.reply("session.snapshot", snapshot([]any{map[string]any{"workspace_id": "w1", "label": "repo", "number": 1}},
		[]any{map[string]any{"tab_id": "w1:t1", "workspace_id": "w1", "label": "deploy", "number": 1}}, agents,
		[]any{map[string]any{"pane_id": restartPane, "tab_id": "w1:t1", "workspace_id": "w1", "cwd": home}}))
}

func claudeInRestartPane(t *testing.T, home string) {
	t.Helper()
	writeOutsideClaude(t, home, sidA, "cli", "busy", nil, nil)
	old := paneEnvOfPID
	paneEnvOfPID = func(pid int) map[string]string {
		if pid == os.Getpid() {
			return map[string]string{herdrPaneEnv: restartPane}
		}
		return nil
	}
	t.Cleanup(func() { paneEnvOfPID = old })
}

func restartRow(t *testing.T, n *Node, list []proto.Session) proto.Session {
	t.Helper()
	if s, ok := byID(list)[sidA]; ok {
		return s
	}
	t.Fatalf("session %s is not listed", sidA)
	return proto.Session{}
}

func notInterrupted(t *testing.T, n *Node, list []proto.Session, when string) {
	t.Helper()
	if s, cause := restartRow(t, n, list), n.stopCause(sidA); s.Status == proto.StatusInterrupted || s.RestartGone() || cause != proto.StopUnknown {
		t.Errorf("%s: status %q, restart_gone %v, stop cause %q for an Agent nothing saw stop", when, s.Status, s.RestartGone(), cause)
	}
}

func TestRestartWaitsForThePanesHostBeforeMarkingInterrupted(t *testing.T) {
	n, f, home := restartedNode(t)
	herdrSilent(f)
	notInterrupted(t, n, cachedSessions(n), "a list before herdr was asked")
	notInterrupted(t, n, listSessions(t, n), "a list herdr did not answer")
	herdrShows(f, home, true)
	list := listSessions(t, n)
	notInterrupted(t, n, list, "once herdr answered")
	if s := restartRow(t, n, list); s.Status != proto.StatusWorking || s.PaneID != restartPane {
		t.Fatalf("once herdr answered: status %q in pane %q, want working in %s", s.Status, s.PaneID, restartPane)
	}
}

func TestRestartLeavesASessionItsProcessStillRuns(t *testing.T) {
	n, f, home := restartedNode(t)
	claudeInRestartPane(t, home)
	herdrShows(f, home, false)
	notInterrupted(t, n, listSessions(t, n), "herdr lists the pane without its claude")
	notInterrupted(t, n, cachedSessions(n), "the next list from the same answer")
}

// Nor does it matter that another session has the pane's number by then, or that a hook from before is replayed after it.
func TestRestartStillMarksAnAgentThatStopped(t *testing.T) {
	n, f, _ := restartedNode(t)
	n.boot.node = n.boot.node.Add(-30 * time.Second)
	mustNoErr(t, os.Chtimes(f.sock, n.boot.node, n.boot.node))
	n.observeReplay(sockRequest{Pane: restartPane}, hookInput{SessionID: sidA, HookEventName: "UserPromptSubmit"}, n.boot.node.Add(-time.Minute))
	n.bindPaneSeen(restartPane, sidB, time.Now)
	herdrSilent(f)
	notInterrupted(t, n, listSessions(t, n), "before herdr answered")
	f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
	if s := restartRow(t, n, listSessions(t, n)); s.Status != proto.StatusInterrupted || !s.RestartGone() || n.stopCause(sidA) != proto.StopRestart {
		t.Fatalf("status %q, restart_gone %v, want %q/true; stop cause %q, want %q", s.Status, s.RestartGone(), proto.StatusInterrupted, n.stopCause(sidA), proto.StopRestart)
	}
}

func TestRestartCauseGoesOnceTheAgentIsSeenRunning(t *testing.T) {
	n, f, home := restartedNode(t)
	n.state.Stopped(sidA, proto.StopRestart)
	herdrShows(f, home, true)
	if s := restartRow(t, n, listSessions(t, n)); s.Status != proto.StatusWorking || n.stopCause(sidA) != proto.StopUnknown {
		t.Fatalf("status %q, want %q; stop cause %q, want none for a running Agent", s.Status, proto.StatusWorking, n.stopCause(sidA))
	}
}

// A personad-only hot restart (herdr socket and host boot both predate the session) never marks an already-stopped
// session as interrupted or overwrites it with StopRestart; a real herdr restart after the session ran still does.
func TestHotRestartVsHerdrRestartBoundary(t *testing.T) {
	n, f, home := herdrNode(t)
	now := time.Now().UTC()
	oldHost := now.Add(-6 * time.Hour)
	n.boot.host, n.boot.node = oldHost, now
	mustNoErr(t, os.Chtimes(f.sock, oldHost, oldHost))
	f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
	cut := recordtest.Row{Launcher: "claude", Cwd: home, Pane: restartPane, StartedAt: oldHost.Add(2 * time.Hour), RanAt: now.Add(-2 * time.Minute).Unix()}
	recordtest.Set(n.state, sidA, cut)
	cut.Pane, cut.StopCause = "w1:p2", proto.StopRestart
	recordtest.Set(n.state, sidB, cut)
	bgTranscript(t, home, home, sidA, "hot-restart")
	bgTranscript(t, home, home, sidB, "stale-restart")

	list := byID(listSessions(t, n))
	if list[sidA].Status != proto.StatusOffline || n.stopCause(sidA) != proto.StopUnknown || list[sidB].Status != proto.StatusOffline {
		t.Fatalf("hot restart: status=%q cause=%q; with a stale StopRestart: status=%q", list[sidA].Status, n.stopCause(sidA), list[sidB].Status)
	}
	mustNoErr(t, os.Chtimes(f.sock, now, now))
	list = byID(listSessions(t, n))
	if list[sidA].Status != proto.StatusInterrupted || !list[sidA].RestartGone() || n.stopCause(sidA) != proto.StopRestart {
		t.Fatalf("herdr restart should mark sidA interrupted+restart_gone: status=%q restart_gone=%v cause=%q", list[sidA].Status, list[sidA].RestartGone(), n.stopCause(sidA))
	}
}
