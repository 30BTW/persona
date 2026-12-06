package node

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// goalTurnLines are the rollout lines of one finished Codex turn: its task_started with trigger, and its
// task_complete with the agent's last message.
func goalTurnLines(id, trigger, message string) []byte {
	start, _ := json.Marshal(map[string]any{"timestamp": time.Now().UTC().Format(time.RFC3339Nano), "type": "event_msg",
		"payload": map[string]any{"type": "task_started", "turn_id": id,
			"turn_attribution": map[string]any{"turn_id": id, "turn_trigger": trigger}}})
	done, _ := json.Marshal(map[string]any{"timestamp": time.Now().UTC().Format(time.RFC3339Nano), "type": "event_msg",
		"payload": map[string]any{"type": "task_complete", "turn_id": id, "last_agent_message": message}})
	return append(append(start, '\n'), append(done, '\n')...)
}

func TestCodexGoalGuardRestart(t *testing.T) {
	for _, manual := range []bool{false, true} {
		name := "guard pause resumes"
		if manual {
			name = "manual pause remains"
		}
		t.Run(name, func(t *testing.T) {
			withStartRolloutVersion(t, "0.172.0")
			n, f, _, _ := codexStartHerdr(t, 100*time.Millisecond)
			f.setScreen("w1:p2", cxEmpty)
			codexGoalAnswers(t, n, f, true, nil)
			startCodexWithGoal(t, n, "the report is written")
			persisted := recordPuts(n.state)
			appendGoalTurn(t, n, "g1", "goal", goalReport("blocked", "", "CI"))
			path := n.codexPath(startThread)
			n.stepCodexGoalGuard(t.Context(), startThread, "w1:p2", path, proto.GoalActive)
			writes := persisted.of(startThread)
			if len(writes) != 1 {
				t.Fatalf("pause made %d durable state writes, want 1", len(writes))
			}
			// Round-trip the state through the manager's wire shape before rebuilding node memory.
			wireJSON, err := json.Marshal(writes[0])
			if err != nil {
				t.Fatal(err)
			}
			var stored db.NodeSession
			if err := json.Unmarshal(wireJSON, &stored); err != nil {
				t.Fatal(err)
			}
			wireJSON, err = json.Marshal(stored)
			if err != nil {
				t.Fatal(err)
			}
			var restored sessionState
			if err := json.Unmarshal(wireJSON, &restored); err != nil {
				t.Fatal(err)
			}
			if manual {
				appendCodexRollout(t, n, codexGoalEvent("the report is written"))
				appendCodexRollout(t, n, codexGoalEventWithStatus("the report is written", proto.GoalPaused))
			}
			n.state = newState()
			n.state.merge(map[string]sessionState{startThread: restored})
			n.goalGuard = codexGoalGuards{}
			appendGoalTurn(t, n, "u1", "user", goalReport("not_done", "one check left", ""))
			n.stepCodexGoalGuard(t.Context(), startThread, "w1:p2", path, proto.GoalPaused)
			want := 1
			if manual {
				want = 0
			}
			if got := strings.Count(strings.Join(f.trace("agent.prompt"), "\n"), "/goal resume"); got != want {
				t.Fatalf("after restart, typed %d resumes, want %d", got, want)
			}
		})
	}
}

func goalReport(status, missing, waiting string) string {
	out := "Did some work.\n\n### Persona 工作报告\n\n- Status: " + status + "\n- Merged: n/a\n" // i18n-ignore: Agent report fixture.
	if missing != "" {
		out += "- Missing: " + missing + "\n"
	}
	if waiting != "" {
		out += "- Waiting: " + waiting + "\n"
	}
	return out + "---\n"
}

func goalTurns(t *testing.T, lines ...[]byte) []codexGoalTurn {
	t.Helper()
	var data []byte
	for _, l := range lines {
		data = append(data, l...)
	}
	return parseCodexGoalTurns(data)
}

func TestReadGoalReport(t *testing.T) {
	for _, c := range []struct {
		message string
		status  string
		waiting bool
	}{
		{goalReport("blocked", "", "CI on the PR"), "blocked", true},
		{goalReport("not_done", "the 60-minute observation window", ""), "not_done", false},
		{goalReport("not_done", "", "the observation window ends at 03:00"), "not_done", true},
		{goalReport("not_done", "", "无"), "not_done", false}, // i18n-ignore: Agent report fixture.
		{goalReport("done", "", "none"), "done", false},
		{"No report at all.", "", false},
		// The last report wins when a message quotes an earlier one.
		{"- Status: blocked\nlater:\n- Status: not_done\n", "not_done", false},
	} {
		status, waiting, _ := readGoalReport(c.message)
		if status != c.status || waiting != c.waiting {
			t.Errorf("readGoalReport(%q) = %q, %v; want %q, %v", c.message, status, waiting, c.status, c.waiting)
		}
	}
	_, _, a := readGoalReport(goalReport("not_done", "page 12 of 200", ""))
	_, _, b := readGoalReport(goalReport("not_done", "page 13 of 200", ""))
	if a != b {
		t.Errorf("a count that only moved is the same report: %q vs %q", a, b)
	}
}

func TestParseCodexGoalTurns(t *testing.T) {
	aborted, _ := json.Marshal(map[string]any{"type": "event_msg", "payload": map[string]any{"type": "turn_aborted", "turn_id": "t3"}})
	turns := goalTurns(t,
		[]byte(`{"type":"event_msg","payload":{"type":"task_complete","turn_id":"t0","last_agent_message":"- Status: done"}}`+"\n"),
		goalTurnLines("t1", "user", goalReport("not_done", "a", "")),
		[]byte("not json\n"),
		goalTurnLines("t2", "goal", goalReport("blocked", "", "approval")),
		append(aborted, '\n'))
	if len(turns) != 4 {
		t.Fatalf("turns %+v", turns)
	}
	if turns[0].trigger != "" || turns[1].trigger != "user" || !turns[2].continuation() || turns[2].status != "blocked" || !turns[2].waiting {
		t.Fatalf("turns %+v", turns)
	}
	if turns[3].id != "t3" || turns[3].status != "" {
		t.Fatalf("aborted turn %+v", turns[3])
	}
}

func TestCodexGoalVerdict(t *testing.T) {
	blocked := goalTurnLines("b", "goal", goalReport("blocked", "", "the PR's CI"))
	waitingUser := goalTurnLines("w", "user", goalReport("not_done", "", "the observation window until 03:00"))
	same := func(id string) []byte { return goalTurnLines(id, "goal", goalReport("not_done", "page 12 of 200", "")) }
	moved := goalTurnLines("m", "goal", goalReport("not_done", "the review of batch 3", ""))
	woken := goalTurnLines("u", "user", goalReport("not_done", "page 40 of 200", ""))
	wokenWaiting := goalTurnLines("u2", "user", goalReport("not_done", "", "CI"))
	plain := func(id string) []byte { return goalTurnLines(id, "goal", "Still working on it.") }
	done := goalTurnLines("d", "goal", goalReport("done", "", ""))
	for _, c := range []struct {
		name          string
		lines         [][]byte
		status        string
		pausedByGuard bool
		want          string
	}{
		{"blocked pauses", [][]byte{blocked}, proto.GoalActive, false, goalGuardPause},
		{"waiting pauses, whoever started the turn", [][]byte{waitingUser}, proto.GoalActive, false, goalGuardPause},
		{"three unchanged continuations pause", [][]byte{same("1"), same("2"), same("3")}, proto.GoalActive, false, goalGuardPause},
		{"two are not enough", [][]byte{same("1"), same("2")}, proto.GoalActive, false, goalGuardNone},
		{"a changed not_done goes on", [][]byte{same("1"), same("2"), moved}, proto.GoalActive, false, goalGuardNone},
		{"a woken turn breaks the run", [][]byte{same("1"), goalTurnLines("u", "user", goalReport("not_done", "page 12 of 200", "")), same("3")},
			proto.GoalActive, false, goalGuardNone},
		{"turns without a report never pause", [][]byte{plain("1"), plain("2"), plain("3"), plain("4")}, proto.GoalActive, false, goalGuardNone},
		{"done is left to Codex", [][]byte{done}, proto.GoalActive, false, goalGuardNone},
		{"a woken turn that moves resumes the guard's pause", [][]byte{blocked, woken}, proto.GoalPaused, true, goalGuardResume},
		{"a woken turn still waiting stays paused", [][]byte{blocked, wokenWaiting}, proto.GoalPaused, true, goalGuardNone},
		{"a continuation never resumes", [][]byte{blocked, moved}, proto.GoalPaused, true, goalGuardNone},
		{"someone else's pause is left alone", [][]byte{blocked, woken}, proto.GoalPaused, false, goalGuardNone},
		{"a blocked or complete goal is Codex's", [][]byte{blocked}, proto.GoalBlocked, false, goalGuardNone},
	} {
		got, reason := codexGoalVerdict(goalTurns(t, c.lines...), c.status, c.pausedByGuard, 3)
		if got != c.want {
			t.Errorf("%s: got %q (%s), want %q", c.name, got, reason, c.want)
		}
	}
	if got, _ := codexGoalVerdict(nil, proto.GoalActive, false, 3); got != goalGuardNone {
		t.Errorf("no turns: %q", got)
	}
}

// A Codex task Agent whose goal turn reports blocked gets Codex's own /goal pause typed once for that turn; a turn
// woken later that moves the work again gets /goal resume.
func TestCodexGoalGuardPausesAndResumes(t *testing.T) {
	withStartRolloutVersion(t, "0.172.0")
	n, f, _, _ := codexStartHerdr(t, 100*time.Millisecond)
	f.setScreen("w1:p2", cxEmpty)
	codexGoalAnswers(t, n, f, true, nil)
	startCodexWithGoal(t, n, "the report is written")
	path := n.codexPath(startThread)
	if path == "" {
		t.Fatal("no rollout")
	}
	goalCommands := func() []string {
		var out []string
		for _, c := range f.trace("agent.prompt") {
			if strings.Contains(c, `"/goal pause"`) || strings.Contains(c, `"/goal resume"`) {
				out = append(out, c)
			}
		}
		return out
	}
	ctx := context.Background()

	appendGoalTurn(t, n, "g1", "goal", goalReport("blocked", "", "the PR's CI"))
	f.after(func(c herdrCall) {
		if c.Method == "agent.prompt" && str(c.Params["text"]) == "/goal pause" {
			f.setScreen("w1:p2", cxBox("/goal pause"))
		}
	})
	n.stepCodexGoalGuard(ctx, startThread, "w1:p2", path, proto.GoalActive)
	n.stepCodexGoalGuard(ctx, startThread, "w1:p2", path, proto.GoalActive) // the same turn: nothing more
	if got := goalCommands(); len(got) != 1 || !strings.Contains(got[0], `"/goal pause"`) {
		t.Fatalf("typed %v", got)
	}

	f.setScreen("w1:p2", cxEmpty)
	appendGoalTurn(t, n, "u1", "user", goalReport("not_done", "page 40 of 200", ""))
	n.stepCodexGoalGuard(ctx, startThread, "w1:p2", path, proto.GoalPaused)
	if got := goalCommands(); len(got) != 2 || !strings.Contains(got[1], `"/goal resume"`) {
		t.Fatalf("typed %v", got)
	}
}

// An older Codex has no /goal pause: nothing is typed.
func TestCodexGoalGuardStructuredWait(t *testing.T) {
	withStartRolloutVersion(t, "0.172.0")
	n, f, _, _ := codexStartHerdr(t, 100*time.Millisecond)
	f.setScreen("w1:p2", cxEmpty)
	codexGoalAnswers(t, n, f, true, nil)
	startCodexWithGoal(t, n, "the report is written")
	appendGoalTurn(t, n, "g1", "goal", "I checked the latest result.")
	var waiting, unavailable atomic.Bool
	waiting.Store(true)
	peer, closePeer := fakeRuntimePeer(t, func(method string, params json.RawMessage) (any, error) {
		var query assistantwire.GoalWaitQuery
		if method != assistantwire.NodeGoalWait || json.Unmarshal(params, &query) != nil || query.SessionID.String() != startThread {
			return nil, errors.New("unexpected goal wait query")
		}
		if unavailable.Load() {
			return nil, errors.New("manager unavailable")
		}
		return assistantwire.GoalWaitReply{Waiting: waiting.Load()}, nil
	})
	t.Cleanup(closePeer)
	n.peer = peer
	n.managerGoalWait.Store(true)
	step := func(status string) {
		n.stepCodexGoalGuard(t.Context(), startThread, "w1:p2", n.codexPath(startThread), status)
	}
	count := func(command string) int {
		return strings.Count(strings.Join(f.trace("agent.prompt"), "\n"), command)
	}
	step(proto.GoalActive)
	step(proto.GoalActive)
	if got := count("/goal pause"); got != 1 {
		t.Fatalf("structured wait typed pause %d times, want 1", got)
	}
	appendGoalTurn(t, n, "u1", "user", goalReport("not_done", "one check remaining", ""))
	step(proto.GoalPaused)
	unavailable.Store(true)
	step(proto.GoalPaused)
	if got := count("/goal resume"); got != 0 {
		t.Fatalf("goal resumed %d times before wait cleared", got)
	}
	unavailable.Store(false)
	waiting.Store(false)
	step(proto.GoalPaused)
	step(proto.GoalPaused)
	if got := count("/goal resume"); got != 1 {
		t.Fatalf("cleared wait typed resume %d times, want 1", got)
	}

	appendGoalTurn(t, n, "u2", "user", goalReport("blocked", "", "CI"))
	waiting.Store(true)
	step(proto.GoalActive)
	waiting.Store(false)
	step(proto.GoalPaused)
	n.goalGuard = codexGoalGuards{} // A restart reloads session state, but loses the guard's turn cache.
	step(proto.GoalActive)
	if pauses, resumes := count("/goal pause"), count("/goal resume"); pauses != 2 || resumes != 2 {
		t.Fatalf("cleared structured wait with a stale blocked report typed %d pauses and %d resumes, want 2 each", pauses, resumes)
	}
	waiting.Store(true)
	step(proto.GoalActive)
	if got := count("/goal pause"); got != 3 {
		t.Fatalf("new structured wait on the same turn typed %d pauses total, want 3", got)
	}
}

func TestCodexGoalGuardLeavesOlderCodexAlone(t *testing.T) {
	withStartRolloutVersion(t, "0.169.0")
	n, f, _, _ := codexStartHerdr(t, 100*time.Millisecond)
	f.setScreen("w1:p2", cxEmpty)
	codexGoalAnswers(t, n, f, true, nil)
	startCodexWithGoal(t, n, "the report is written")
	appendGoalTurn(t, n, "g1", "goal", goalReport("blocked", "", "CI"))
	n.stepCodexGoalGuard(context.Background(), startThread, "w1:p2", n.codexPath(startThread), proto.GoalActive)
	for _, c := range f.trace("agent.prompt") {
		if strings.Contains(c, `"/goal pause"`) {
			t.Fatalf("typed %v", f.trace("agent.prompt"))
		}
	}
}

// appendGoalTurn appends one finished turn to the started thread's rollout.
func appendGoalTurn(t *testing.T, n *Node, id, trigger, message string) {
	t.Helper()
	for _, l := range strings.Split(strings.TrimSpace(string(goalTurnLines(id, trigger, message))), "\n") {
		appendCodexRollout(t, n, []byte(l))
	}
}
