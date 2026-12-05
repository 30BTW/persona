//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestTaskStateNoteEdit(t *testing.T) {
	now := time.Now().UTC()
	task := Task{Repeat: repeatDaily}
	if err := editTaskState(&task, Task{FreshEachRun: true}, map[string]json.RawMessage{
		"fresh_each_run": json.RawMessage("true"),
		"state_text":     json.RawMessage(`"last issue #12"`),
	}, now); err != nil {
		t.Fatal(err)
	}
	if !task.FreshEachRun || task.StateNote.Text != "last issue #12" || task.StateNote.Revision != 1 || !task.StateNote.UpdatedAt.Equal(now) {
		t.Fatalf("unexpected task state: %+v", task.StateNote)
	}
	if err := editTaskState(&task, Task{}, nil, now); err != nil || !task.FreshEachRun || task.StateNote.Revision != 1 {
		t.Fatal("an older client cleared a continuity setting")
	}
	oversize, _ := json.Marshal(strings.Repeat("界", 1366))
	if err := editTaskState(&task, Task{}, map[string]json.RawMessage{"state_text": oversize}, now); err == nil || !strings.Contains(err.Error(), "4096") {
		t.Fatalf("oversize note: %v", err)
	}
	if task.StateNote.Revision != 1 {
		t.Fatal("an oversize note changed the saved revision")
	}
}

func TestTaskStateDraftCommitChecksSessionAndRevision(t *testing.T) {
	ctx := context.Background()
	s := newStorelessService(t, newFakeHub())
	task := Task{ID: "test", Repeat: repeatInterval, LastSessionID: "scheduled"}
	setTasks(s, task)

	stage := func(machine, session, text string) {
		task.stateRunKey = s.openTaskStateDraft()
		s.sched.mu.Lock()
		s.sched.stateDrafts[task.stateRunKey] = taskStateDraft{machine: machine, session: session, text: text}
		s.sched.mu.Unlock()
	}
	run := ScheduleRun{MachineID: "machine", SessionID: "scheduled"}
	stage("machine", "another", "wrong session")
	s.finishTaskState(ctx, task, run)
	current, _ := taskByID(s, task.ID)
	if current.StateNote != nil {
		t.Fatal("another conversation changed the task state")
	}
	stage("machine", "scheduled", "last issue #12")
	s.finishTaskState(ctx, task, run)
	current, _ = taskByID(s, task.ID)
	if current.StateNote == nil || current.StateNote.Text != "last issue #12" || current.StateNote.Revision != 1 {
		t.Fatalf("missing state: %+v", current.StateNote)
	}
	stage("machine", "scheduled", "stale update")
	s.finishTaskState(ctx, task, run)
	current, _ = taskByID(s, task.ID)
	if current.StateNote.Text != "last issue #12" || current.StateNote.Revision != 1 {
		t.Fatalf("stale run overwrote state: %+v", current.StateNote)
	}
}

func TestTaskStateFreshRunStartsNewConversationWithSavedNote(t *testing.T) {
	node := newFakeHub().withMachine()
	s := New(Options{Hub: node, Logf: testLogf(t)})
	setTasks(s, Task{
		ID: "patrol", Title: "Patrol", Prompt: "Check for changes", Repeat: repeatInterval,
		EveryMinutes: 30, Enabled: true, FreshEachRun: true,
		StateNote: &TaskStateNote{Text: "last issue #12", Revision: 1},
	})
	first, err := runNow(t, s, "patrol")
	if err != nil {
		t.Fatal(err)
	}
	second, err := runNow(t, s, "patrol")
	if err != nil {
		t.Fatal(err)
	}
	send := node.lastSend(t)
	if send["session_id"] != nil && send["session_id"] != "" || first.SessionID == second.SessionID {
		t.Fatalf("fresh run reused %q: %+v", first.SessionID, send)
	}
	if prompt := send["text"].(string); !strings.Contains(prompt, "last issue #12") || !strings.Contains(prompt, "schedule_state_set") {
		t.Fatalf("fresh run did not receive its note and write instructions: %q", prompt)
	}
}

func TestTaskStateSurvivesRestartAndSkippedRun(t *testing.T) {
	s, _, store := scheduleStorageFixture(t)
	body := `{"title":"Daily","prompt":"Example","repeat":"daily","time":"09:00","enabled":true,"fresh_each_run":true,"state_text":"last issue #12"}`
	if response := scheduleRequest(s, "PUT", "tasks/daily", body); response.Code != 200 {
		t.Fatalf("saving note: %d %s", response.Code, response.Body)
	}
	s.recordRun(ScheduleRun{RefID: "daily", Status: runSkipped})
	s.recordRun(ScheduleRun{RefID: "daily", Status: runFailed, SessionID: "failed"})
	assertScheduleStored(t, s, store)
	restarted := newServiceOn(t, newFakeHub(), store)
	task, ok := taskByID(restarted, "daily")
	if !ok || !task.FreshEachRun || task.StateNote == nil || task.StateNote.Text != "last issue #12" || task.StateNote.Revision != 1 {
		t.Fatalf("reloaded state: %+v", task)
	}
}

func TestTaskStateDiscardsDraftWhenRunCannotBeRegistered(t *testing.T) {
	ctx := t.Context()
	store := &flakyScheduleStore{data: map[string][]byte{}}
	task := Task{ID: "daily", Repeat: repeatDaily, StateNote: &TaskStateNote{Text: "previous cursor", Revision: 1}}
	if err := store.PutSetting(ctx, tasksKey, []Task{task}); err != nil {
		t.Fatal(err)
	}
	node := newFakeHub().withMachine()
	s := newServiceOn(t, node, store)
	task.stateRunKey = s.openTaskStateDraft()
	// The state instructions belong to the dispatched scheduled prompt (as the hub sends it, its source in front), not a
	// separate injected notice.
	now := time.Now().UTC()
	sent := prompts.MessageSourceText(taskPrompt(task, now, now, time.UTC, false, false, false), taskMessageSource(task))
	node.setItems(proto.Item{Role: "user", Kind: proto.KindText, Text: sent})
	args, _ := json.Marshal(map[string]string{"run_key": task.stateRunKey, "text": "new cursor"})
	result, err := s.toolScheduleStateSet(ctx, "server", "scheduled", args)
	if err != nil || !strings.Contains(result, "not yet saved") {
		t.Fatalf("staging an already dispatched turn: %q, %v", result, err)
	}
	// Fail registration after the dispatched turn has staged its state.
	store.failReads(true)
	s.startScheduledRun(ScheduleRun{RefID: task.ID, MachineID: "server", SessionID: "scheduled"}, task, &Device{ID: "server"})
	store.failReads(false)
	if _, err := s.toolScheduleStateSet(ctx, "server", "scheduled", args); err == nil || !strings.Contains(err.Error(), "no longer accepting state") {
		t.Fatalf("the unregistered run still accepts state: %v", err)
	}
	tasks, runs := scheduleState(s)
	if len(runs) != 0 || len(tasks) != 1 || tasks[0].StateNote == nil ||
		tasks[0].StateNote.Text != "previous cursor" || tasks[0].StateNote.Revision != 1 {
		t.Fatalf("reloaded tasks and runs after storage recovered: %+v, %+v", tasks, runs)
	}
}

func TestTaskStateDiscardsDraftWhenPreviousRunIsBusy(t *testing.T) {
	node := readyHub()
	node.setSessions("server", proto.Session{SessionID: "busy", Status: proto.StatusWorking, State: proto.StateWorking})
	s := newStorelessService(t, node)
	task := Task{ID: "patrol", Repeat: repeatInterval, EveryMinutes: 30, Enabled: true, FreshEachRun: true,
		RunMachineID: "server", RunSessionID: "busy", RunLauncher: "claude"}
	sc := setTasks(s, task)
	now := time.Now()
	for _, manual := range []bool{false, true} {
		if _, err := s.runTask(task, now, now, manual, false); !errors.Is(err, errTaskBusy) {
			t.Fatalf("manual=%v: run did not skip the busy chat: %v", manual, err)
		}
		sc.mu.Lock()
		drafts := len(sc.stateDrafts)
		sc.mu.Unlock()
		if drafts != 0 {
			t.Fatalf("manual=%v: skipped run left %d state draft(s)", manual, drafts)
		}
	}
	_, runs := scheduleState(s)
	if len(runs) != 2 || runs[0].SessionID != "busy" || runs[1].SessionID != "busy" {
		t.Fatalf("skipped runs should still link to the busy chat: %+v", runs)
	}
}

func TestTaskStateFiveFreshRunsCarryOnlyNewFindings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		node := newFakeHub().withMachine()
		s := New(Options{Hub: node, Logf: testLogf(t)})
		s.turnPoll = time.Second
		s.runRetry = time.Minute
		setTasks(s, Task{
			ID: "patrol", Title: "Patrol", Prompt: "Report only new issues", Repeat: repeatInterval,
			EveryMinutes: 30, Enabled: true, FreshEachRun: true,
		})
		seenSessions := map[string]bool{}
		for issue := 101; issue <= 105; issue++ {
			session, err := runNow(t, s, "patrol")
			if err != nil {
				t.Fatal(err)
			}
			if seenSessions[session.SessionID] {
				t.Fatalf("reused session %s", session.SessionID)
			}
			seenSessions[session.SessionID] = true
			prompt := node.lastSend(t)["text"].(string)
			if issue > 101 && !strings.Contains(prompt, fmt.Sprintf("last reported #%d", issue-1)) {
				t.Fatalf("run %d did not receive the prior cursor: %s", issue, prompt)
			}
			_, suffix, ok := strings.Cut(prompt, "call schedule_state_set with run_key ")
			if !ok {
				t.Fatalf("run %d lacks a state key", issue)
			}
			key, _, _ := strings.Cut(suffix, " ")
			user := proto.Item{ID: "scheduled", Role: "user", Kind: proto.KindText, Text: prompt}
			node.setItems(user)
			node.setSessions("server", proto.Session{SessionID: session.SessionID, Status: proto.StatusWorking, State: proto.StateWorking})
			synctest.Wait()
			<-time.After(2 * s.turnPoll)
			synctest.Wait()
			note := fmt.Sprintf("last reported #%d", issue)
			args, _ := json.Marshal(map[string]string{"run_key": key, "text": note})
			if _, err := s.runTool(t.Context(), "server", session.SessionID, "schedule_state_set", args); err != nil {
				t.Fatal(err)
			}
			staged, _ := taskByID(s, "patrol")
			if staged.StateNote.revision() != uint64(issue-101) {
				t.Fatal("a working turn committed its draft")
			}
			node.setItems(user, proto.Item{ID: "report", Role: "assistant", Kind: proto.KindText, Text: fmt.Sprintf("New issue #%d", issue)})
			node.setSessions("server", proto.Session{SessionID: session.SessionID, Status: proto.StatusDone, State: proto.StateIdle})
			<-time.After(3 * s.turnPoll)
			synctest.Wait()
			task, _ := taskByID(s, "patrol")
			if task.StateNote == nil || task.StateNote.Text != note || task.StateNote.Revision != uint64(issue-100) {
				t.Fatalf("run %d did not commit the cursor: %+v", issue, task.StateNote)
			}
		}
	})
}

func TestTaskStateRecurringFollowupLeavesMainChat(t *testing.T) {
	node := readyHub()
	node.settings = &Settings{Main: "main", Timezone: "UTC"}
	s := newStorelessService(t, node)
	before := len(s.tasksView(t.Context(), nil))
	attestScheduleOwner(t, s, "server", "main")
	if _, err := s.toolScheduleFollowup(t.Context(), "server", "main", json.RawMessage(
		`{"title":"Public issue patrol","prompt":"Report only changes","every":"30m","user_requested":true}`,
	)); err != nil {
		t.Fatal(err)
	}
	tasks := s.tasksView(t.Context(), nil)
	if len(tasks) != before+1 {
		t.Fatalf("expected one new task, got %d", len(tasks)-before)
	}
	for _, task := range tasks {
		if task.Title != "Public issue patrol" {
			continue
		}
		if task.SessionID != "" || task.FreshEachRun {
			t.Fatalf("expected the task's own reusable chat: %+v", task)
		}
		first, err := runNow(t, s, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		second, err := runNow(t, s, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if first.SessionID == "" || first.SessionID == "main" || second.SessionID != first.SessionID {
			t.Fatalf("recurring runs should share a task chat: first %q, second %q", first.SessionID, second.SessionID)
		}
		return
	}
	t.Fatal("the patrol was not saved")
}

// A scheduled task that keeps one conversation (not FreshEachRun) is a resumed session. Its prompts are injected, so
// the node's one-turn page does not stop at them and reaches back into the previous run's prompt, which carries the
// previous run's key. The key of the current turn must still be accepted, and the previous one still refused.
func TestTaskStateSetInResumedSessionReadsCurrentTurnKey(t *testing.T) {
	ctx := context.Background()
	node := newFakeHub().withMachine()
	s := newStorelessService(t, node)
	task := Task{ID: "patrol", Repeat: repeatInterval, EveryMinutes: 30}
	task.stateRunKey = s.openTaskStateDraft()
	previous := task
	previous.stateRunKey = s.openTaskStateDraft() // the previous run's draft is still open: only the prompt check can refuse it
	prompt := func(task Task) proto.Item {
		return proto.Item{Role: "user", Kind: proto.KindText, Text: hubRunPrompt(task.stateRunKey, "")}
	}
	node.pageTurns = true // the page starts at the last prompt the node counts, which a scheduled one is not
	node.setItems(prompt(previous), proto.Item{Role: "assistant", Kind: proto.KindText, Text: "done"}, prompt(task))

	stale, _ := json.Marshal(map[string]string{"run_key": previous.stateRunKey, "text": "stale"})
	if _, err := s.toolScheduleStateSet(ctx, "server", "scheduled", stale); err == nil || !strings.Contains(err.Error(), "current scheduled turn") {
		t.Fatalf("the previous turn's key was accepted: %v", err)
	}
	current, _ := json.Marshal(map[string]string{"run_key": task.stateRunKey, "text": "new cursor"})
	if result, err := s.toolScheduleStateSet(ctx, "server", "scheduled", current); err != nil || !strings.Contains(result, "not yet saved") {
		t.Fatalf("the current turn's key was refused: %q, %v", result, err)
	}
	other, _ := json.Marshal(map[string]string{"run_key": "0123456789abcdef0123456789abcdef", "text": "x"})
	if _, err := s.toolScheduleStateSet(ctx, "server", "scheduled", other); err == nil {
		t.Fatal("a key from no turn was accepted")
	}
}

func TestCurrentTaskStateRun(t *testing.T) {
	user := func(text string) proto.Item { return proto.Item{Role: "user", Kind: proto.KindText, Text: text} }
	run := func(key string) proto.Item { return user(hubRunPrompt(key, "")) }
	queued := user("another message")
	queued.Queued = true
	queuedRun := run("aaa")
	queuedRun.Queued = true
	peer := user("from another conversation")
	peer.From = "other"
	peerRun := user(hubRunPrompt("old", ""))
	peerRun.From = "other"
	app := user(hubRunPrompt("old", ""))
	app.ClientMsgID = "c1"
	woke := proto.Item{Role: "system", Kind: proto.KindNotice, Text: "background task finished", Wake: true}
	reply := proto.Item{Role: "assistant", Kind: proto.KindText, Text: "ok"}
	typed := []proto.Item{run("old"), reply, run("aaa"), reply, user(typedRunKey("old"))}
	both := user(runLineOf(hubRunPrompt("old", "")) + "\n" + runLineOf(hubRunPrompt("aaa", "")))
	legacy := user("⏰ Patrol（定时任务，每 30 分钟）" + taskStatePrompt(Task{Repeat: repeatInterval, stateRunKey: "aaa"}))
	for name, tc := range map[string]struct {
		items []proto.Item
		key   string
		want  bool
	}{
		"only turn":         {[]proto.Item{run("aaa")}, "aaa", true},
		"paged back a turn": {[]proto.Item{run("old"), run("aaa")}, "aaa", true},
		"previous key":      {[]proto.Item{run("old"), reply, run("aaa")}, "old", false},
		"queued is no turn": {[]proto.Item{run("old"), run("aaa"), queued}, "aaa", true},
		// #8913: what comes after the run's prompt goes on with the run.
		"later plain prompt":   {[]proto.Item{run("aaa"), reply, user("📋 督办：check the PR")}, "aaa", true},
		"woken by its notice":  {[]proto.Item{run("aaa"), reply, woke, reply}, "aaa", true},
		"another chat's words": {[]proto.Item{run("aaa"), reply, peer, reply}, "aaa", true},
		"queued run prompt":    {[]proto.Item{run("old"), reply, user("busy"), queuedRun}, "aaa", true},
		"next run's prompt":    {[]proto.Item{run("old"), reply, user("📋 督办"), reply, run("aaa")}, "old", false},
		"in no prompt here":    {[]proto.Item{run("aaa"), reply, user("x")}, "bbb", false},
		"no items":             {nil, "aaa", false},
		"prefix of the key":    {[]proto.Item{run("aaab")}, "aaa", false},
		// #9043: only a prompt the hub sent for a run hands out a key, whatever else carries its words.
		"the owner typed an earlier key":     {typed, "old", false},
		"the run's own key after that":       {typed, "aaa", true},
		"the owner pasted a run's line":      {[]proto.Item{run("aaa"), reply, user(runLineOf(hubRunPrompt("old", "")))}, "old", false},
		"both runs' lines in one message":    {[]proto.Item{run("old"), reply, run("aaa"), reply, both}, "old", false},
		"an app's message, whatever it says": {[]proto.Item{run("aaa"), reply, app}, "old", false},
		"the owner quoted a run's prompt": {[]proto.Item{run("aaa"), reply, user(prompts.ProtectUserMessage(hubRunPrompt("old", "")))},
			"old", false},
		"another chat sent a run's prompt": {[]proto.Item{run("aaa"), reply, peerRun}, "old", false},
		"an earlier key in the saved state": {[]proto.Item{run("old"), reply, user(hubRunPrompt("aaa", runLineOf(hubRunPrompt("old", ""))))},
			"old", false},
		"a run's line alone":                 {[]proto.Item{user(runLineOf(hubRunPrompt("aaa", "")))}, "aaa", false},
		"an older run's template, no source": {[]proto.Item{legacy}, "aaa", true},
	} {
		if got := currentTaskStateRun(tc.items, tc.key); got != tc.want {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
}

// #8913: a run's turn ends while a subagent it launched async still runs. An assistant conversation then reads as done,
// not working, and its row lists no subagents; the subagent's notice wakes it later, and a supervision message and
// another conversation's message come in between. The run stages its state with its own key once all that is in; the
// draft stays open until the subagent has reported back and the conversation is idle, and then the state is saved. An
// earlier run's key (its draft still open: only the key check can refuse it), a key no prompt in this conversation
// carries, and the run's own key after the run is over are refused.
func TestTaskStateRunGoesOnAfterItsBackgroundWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		node := newFakeHub().withMachine()
		node.pageTurns = true
		s := New(Options{Hub: node, Logf: testLogf(t)})
		s.turnPoll = time.Second
		s.runRetry = time.Minute
		setTasks(s, Task{ID: "patrol", Title: "Patrol", Prompt: "Report only new issues", Repeat: repeatInterval, EveryMinutes: 120, Enabled: true})
		earlier := Task{ID: "patrol", Repeat: repeatInterval}
		earlier.stateRunKey = s.openTaskStateDraft()
		elsewhere := s.openTaskStateDraft() // a run in another conversation: its prompt is not here
		session, err := runNow(t, s, "patrol")
		if err != nil {
			t.Fatal(err)
		}
		sid := session.SessionID
		prompt := node.lastSend(t)["text"].(string)
		_, suffix, ok := strings.Cut(prompt, "call schedule_state_set with run_key ")
		if !ok {
			t.Fatal("the run's prompt lacks a state key")
		}
		key, _, _ := strings.Cut(suffix, " ")
		stage := func(key, text string) (string, error) {
			args, _ := json.Marshal(map[string]string{"run_key": key, "text": text})
			return s.runTool(t.Context(), "server", sid, "schedule_state_set", args)
		}
		idle := proto.Session{SessionID: sid, Assistant: true, Status: proto.StatusDone, State: proto.StateUnread}
		working := proto.Session{SessionID: sid, Assistant: true, Status: proto.StatusWorking, State: proto.StateWorking}
		items := []proto.Item{
			{ID: "earlier", Role: "user", Kind: proto.KindText, Text: hubRunPrompt(earlier.stateRunKey, "")},
			{ID: "earlier-report", Role: "assistant", Kind: proto.KindText, Text: "New issue #100"},
			{ID: "run", Role: "user", Kind: proto.KindText, Text: prompt},
			{ID: "launch", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Agent", ToolUseID: "toolu_a1"},
			{ID: "launched", Role: "user", Kind: proto.KindToolResult, ToolUseID: "toolu_a1",
				Text: "Async agent launched successfully. (This tool result is internal metadata.)\nagentId: a1 (internal ID)"},
		}
		node.setItems(items...)
		node.setSessions("server", working)
		synctest.Wait()
		<-time.After(2 * s.turnPoll)
		synctest.Wait()

		// The turn ends; the subagent runs on.
		items = append(items, proto.Item{ID: "wait", Role: "assistant", Kind: proto.KindText, Text: "Waiting for the subagent."})
		node.setItems(items...)
		node.setSessions("server", idle)
		<-time.After(20 * s.turnPoll)
		synctest.Wait()
		s.sched.mu.Lock()
		_, open := s.sched.stateDrafts[key]
		s.sched.mu.Unlock()
		if !open {
			t.Fatal("the run was over while its background work still ran")
		}

		// A supervision message and another conversation's message come in, then the subagent's notice wakes it.
		items = append(items,
			proto.Item{ID: "supervision", Role: "user", Kind: proto.KindText, Text: "📋 督办：how far is the patrol?"},
			proto.Item{ID: "answer", Role: "assistant", Kind: proto.KindText, Text: "Still waiting."},
			proto.Item{ID: "peer", Role: "user", Kind: proto.KindText, Text: "the build is green", From: "other"},
			proto.Item{ID: "thanks", Role: "assistant", Kind: proto.KindText, Text: "Noted."},
		)
		node.setItems(items...)
		<-time.After(6 * s.turnPoll) // idle again in between: the subagent has not reported back, the run goes on
		synctest.Wait()
		items = append(items, proto.Item{ID: "notice", Role: "system", Kind: proto.KindNotice, Wake: true, Text: "subagent finished",
			Task: &proto.TaskNote{Kind: "agent", Status: "completed", TaskID: "a1", ToolUseID: "toolu_a1"}})
		node.setItems(items...)
		node.setSessions("server", working)
		synctest.Wait()

		if _, err := stage(earlier.stateRunKey, "stale"); err == nil || !strings.Contains(err.Error(), "current scheduled turn") {
			t.Fatalf("an earlier run's key was accepted: %v", err)
		}
		if _, err := stage(elsewhere, "elsewhere"); err == nil || !strings.Contains(err.Error(), "current scheduled turn") {
			t.Fatalf("a key from no prompt here was accepted: %v", err)
		}
		if result, err := stage(key, "last reported #101"); err != nil || !strings.Contains(result, "not yet saved") {
			t.Fatalf("the run's key was refused after its background work woke it: %q, %v", result, err)
		}
		if task, _ := taskByID(s, "patrol"); task.StateNote != nil {
			t.Fatal("a run still at work saved its state")
		}

		items = append(items, proto.Item{ID: "report", Role: "assistant", Kind: proto.KindText, Text: "New issue #101"})
		node.setItems(items...)
		node.setSessions("server", idle)
		<-time.After(4 * s.turnPoll)
		synctest.Wait()
		task, _ := taskByID(s, "patrol")
		if task.StateNote == nil || task.StateNote.Text != "last reported #101" {
			t.Fatalf("the run's state was not saved: %+v", task.StateNote)
		}
		if _, err := stage(key, "late"); err == nil || !strings.Contains(err.Error(), "no longer accepting") {
			t.Fatalf("a run that is over took state: %v", err)
		}
	})
}

// A run that staged its state before its turn ended is saved then, as before #8913, even with background work left
// running: it does not wait for that work.
func TestTaskStateStagedBeforeTheStopIsSavedAtTheStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		node := newFakeHub().withMachine()
		s := New(Options{Hub: node, Logf: testLogf(t)})
		s.turnPoll = time.Second
		s.runRetry = time.Minute
		setTasks(s, Task{ID: "patrol", Title: "Patrol", Prompt: "Report only new issues", Repeat: repeatInterval, EveryMinutes: 120, Enabled: true})
		session, err := runNow(t, s, "patrol")
		if err != nil {
			t.Fatal(err)
		}
		prompt := node.lastSend(t)["text"].(string)
		_, suffix, _ := strings.Cut(prompt, "call schedule_state_set with run_key ")
		key, _, _ := strings.Cut(suffix, " ")
		items := []proto.Item{
			{ID: "run", Role: "user", Kind: proto.KindText, Text: prompt},
			{ID: "launched", Role: "user", Kind: proto.KindToolResult, ToolUseID: "toolu_b1",
				Text: "Command running in background with ID: b1. Output is being written to: /tmp/b1.output"},
		}
		node.setItems(items...)
		node.setSessions("server", proto.Session{SessionID: session.SessionID, Assistant: true, Status: proto.StatusWorking, State: proto.StateWorking})
		synctest.Wait()
		<-time.After(2 * s.turnPoll)
		synctest.Wait()
		args, _ := json.Marshal(map[string]string{"run_key": key, "text": "cursor 7"})
		if _, err := s.runTool(t.Context(), "server", session.SessionID, "schedule_state_set", args); err != nil {
			t.Fatal(err)
		}
		node.setItems(append(items, proto.Item{ID: "done", Role: "assistant", Kind: proto.KindText, Text: "Done; the command runs on."})...)
		node.setSessions("server", proto.Session{SessionID: session.SessionID, Assistant: true, Status: proto.StatusDone, State: proto.StateUnread})
		<-time.After(4 * s.turnPoll)
		synctest.Wait()
		if task, _ := taskByID(s, "patrol"); task.StateNote == nil || task.StateNote.Text != "cursor 7" {
			t.Fatalf("a run that staged before its stop was not saved at the stop: %+v", task.StateNote)
		}
	})
}

func TestRunBackground(t *testing.T) {
	user := func(text string) proto.Item { return proto.Item{Role: "user", Kind: proto.KindText, Text: text} }
	prompt := func(key string) proto.Item { return user(hubRunPrompt(key, "")) }
	launched := func(id, text string) proto.Item {
		return proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: id, Text: text}
	}
	ended := func(id, status string) proto.Item {
		return proto.Item{Role: "system", Kind: proto.KindNotice, Task: &proto.TaskNote{Status: status, ToolUseID: id}}
	}
	agent := launched("a", "Async agent launched successfully.\nagentId: a1 (internal ID)")
	shell := launched("b", "Command running in background with ID: b1. Output is being written to: /tmp/b1")
	moved := launched("c", "Command was moved to the background (ID: c1) after 2m")
	monitor := launched("m", "Monitor started (task m1, expires in 30m unless stopped)")
	plain := launched("p", "ok")
	for name, tc := range map[string]struct {
		items []proto.Item
		want  int
	}{
		"none":                  {[]proto.Item{prompt("k"), plain}, 0},
		"an async subagent":     {[]proto.Item{prompt("k"), agent}, 1},
		"commands":              {[]proto.Item{prompt("k"), shell, moved}, 2},
		"reported back":         {[]proto.Item{prompt("k"), agent, shell, ended("a", "completed"), ended("b", "failed")}, 0},
		"still running":         {[]proto.Item{prompt("k"), agent, ended("a", "running")}, 1},
		"a monitor is no end":   {[]proto.Item{prompt("k"), monitor}, 0},
		"before the run":        {[]proto.Item{agent, prompt("k")}, 0},
		"another run's work":    {[]proto.Item{prompt("old"), agent}, 0},
		"no prompt":             {[]proto.Item{agent}, 0},
		"after a later message": {[]proto.Item{prompt("k"), agent, user("📋 督办"), shell}, 2},
		// #9043: the run starts at its prompt, not at a message that only carries a key's words.
		"after the run's key typed": {[]proto.Item{prompt("k"), agent, user(typedRunKey("k")), shell}, 2},
		"after another key typed":   {[]proto.Item{prompt("k"), agent, user(typedRunKey("old"))}, 1},
	} {
		if got := runBackground(tc.items, "k"); got != tc.want {
			t.Errorf("%s: got %d, want %d", name, got, tc.want)
		}
	}
}

func TestRunPromptAnswered(t *testing.T) {
	prompt := func(key string) proto.Item {
		return proto.Item{ID: "p-" + key, Role: "user", Kind: proto.KindText, Text: hubRunPrompt(key, "")}
	}
	toolUse := func(id string) proto.Item {
		return proto.Item{ID: "tu-" + id, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: id}
	}
	toolRes := func(id string) proto.Item {
		return proto.Item{ID: "tr-" + id, Role: "user", Kind: proto.KindToolResult, ToolUseID: id, Text: "ok"}
	}
	thinking := proto.Item{ID: "th", Role: "assistant", Kind: proto.KindThinking, Text: "planning"}
	reply := proto.Item{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "Done."}
	turnDone := proto.Item{ID: "td", Role: "system", Kind: turnDurationKind}

	for name, tc := range map[string]struct {
		items []proto.Item
		want  bool
	}{
		"unanswered prompt":           {[]proto.Item{prompt("k")}, false},
		"pending tool use":            {[]proto.Item{prompt("k"), toolUse("t1")}, false},
		"trailing thinking":           {[]proto.Item{prompt("k"), thinking}, false},
		"narration then pending tool": {[]proto.Item{prompt("k"), reply, toolUse("t1")}, false},
		"tool result then thinking":   {[]proto.Item{prompt("k"), toolUse("t1"), toolRes("t1"), thinking}, false},
		"one of two tools pending":    {[]proto.Item{prompt("k"), toolUse("t1"), toolUse("t2"), toolRes("t1")}, false},
		"unkeyed tool use pending":    {[]proto.Item{prompt("k"), toolUse("")}, false},
		"unkeyed tool use resolved":   {[]proto.Item{prompt("k"), toolUse(""), toolRes("")}, true},
		"completed tool only turn":    {[]proto.Item{prompt("k"), toolUse("t1"), toolRes("t1")}, true},
		"completed text reply":        {[]proto.Item{prompt("k"), toolUse("t1"), toolRes("t1"), reply}, true},
		"turn duration closes turn":   {[]proto.Item{prompt("k"), toolUse("t1"), turnDone}, true},
		"different run key":           {[]proto.Item{prompt("other"), reply}, false},
	} {
		if got := runPromptAnswered(tc.items, "k"); got != tc.want {
			t.Errorf("%s: runPromptAnswered = %v, want %v", name, got, tc.want)
		}
	}
}

// Regression test: when cached session status lags at idle/done while a scheduled turn is already emitting
// mid-turn items (startup system notices, thinking, tool_use, tool_result, or brief pre-tool narration),
// waitTurnEndTracked and finishTaskStateRun must keep the watcher and state draft open until the turn finishes.
func TestScheduledWatchStaysOpenDuringMidTurnItems(t *testing.T) {
	t.Run("mid-turn tool_use thinking and system items with stale done status", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			node := newFakeHub().withMachine()
			s := New(Options{Hub: node, Logf: testLogf(t)})
			s.turnPoll, s.runRetry = time.Second, time.Minute
			setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main-1", "server" })
			node.known["reused"] = true
			node.setSessions("server", proto.Session{
				SessionID: "reused", MachineID: "server", Assistant: true,
				Status: proto.StatusDone, State: proto.StateIdle, Cwd: "/tmp/work",
			})
			node.setItems(proto.Item{ID: "prev", Role: "assistant", Kind: proto.KindText, Text: "prior run"})

			task := Task{
				ID: "evening", Title: "Evening review", Prompt: "Collect updates.",
				Repeat: repeatDaily, Time: "20:00", Enabled: true,
				MachineID: "server", SessionID: "reused",
			}
			setTasks(s, task)
			sess, err := runNow(t, s, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			prompt := node.lastSend(t)["text"].(string)
			key := extractRunKey(t, prompt)
			pItem := proto.Item{ID: "u-run", Role: "user", Kind: proto.KindText, Text: prompt, Source: taskMessageSource(task)}

			// Cached status remains StatusDone while startup system item, thinking, and tool_use land.
			node.setItems(pItem, proto.Item{ID: "sys-1", Role: "system", Kind: "system", Text: "session ready"})
			synctest.Wait()
			<-time.After(3 * s.turnPoll)
			synctest.Wait()

			node.setItems(pItem, proto.Item{ID: "th-1", Role: "assistant", Kind: proto.KindThinking, Text: "checking"})
			<-time.After(3 * s.turnPoll)
			synctest.Wait()

			node.setItems(pItem, proto.Item{ID: "tu-1", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "c1"})
			<-time.After(4 * s.turnPoll)
			synctest.Wait()

			// The state draft must still be open so schedule_state_set succeeds.
			if _, err := s.runTool(t.Context(), "server", sess.SessionID, "schedule_state_set", mergedRunArgs(key, "cursor-v2")); err != nil {
				t.Fatalf("schedule_state_set rejected while turn was running tools: %v", err)
			}

			// Final assistant reply lands and remains stable across two polls.
			node.setItems(
				pItem,
				proto.Item{ID: "tu-1", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "c1"},
				proto.Item{ID: "tr-1", Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: "ok"},
				proto.Item{ID: "a-final", Role: "assistant", Kind: proto.KindText, Text: "Summary ready."},
			)
			<-time.After(4 * s.turnPoll)
			synctest.Wait()

			got, _ := taskByID(s, task.ID)
			if got.StateNote == nil || got.StateNote.Text != "cursor-v2" || got.StateNote.Revision != 1 {
				t.Fatalf("state note not committed after stale-status turn finished: %+v", got.StateNote)
			}
		})
	})

	t.Run("mid-turn narration text before tool_use does not end watch on first poll", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			node := newFakeHub().withMachine()
			s := New(Options{Hub: node, Logf: testLogf(t)})
			s.turnPoll, s.runRetry = time.Second, time.Minute
			setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main-1", "server" })
			node.setSessions("server", proto.Session{
				SessionID: "s1", MachineID: "server", Assistant: true,
				Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/tmp/work",
			})
			task := Task{ID: "digest", Title: "Digest", Prompt: "Build digest.", Repeat: repeatInterval, EveryMinutes: 60, Enabled: true}
			setTasks(s, task)
			sess, err := runNow(t, s, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			prompt := node.lastSend(t)["text"].(string)
			key := extractRunKey(t, prompt)
			pItem := proto.Item{ID: "u-run", Role: "user", Kind: proto.KindText, Text: prompt, Source: taskMessageSource(task)}

			// Brief narration text appears on poll 1, then immediately moves to tool_use before poll 2.
			node.setItems(pItem, proto.Item{ID: "narr-1", Role: "assistant", Kind: proto.KindText, Text: "Checking now."})
			synctest.Wait()
			<-time.After(s.turnPoll)
			synctest.Wait()

			node.setItems(pItem,
				proto.Item{ID: "narr-1", Role: "assistant", Kind: proto.KindText, Text: "Checking now."},
				proto.Item{ID: "tu-2", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "c2"},
			)
			<-time.After(3 * s.turnPoll)
			synctest.Wait()

			if _, err := s.runTool(t.Context(), "server", sess.SessionID, "schedule_state_set", mergedRunArgs(key, "digest-2")); err != nil {
				t.Fatalf("schedule_state_set rejected after narration+tool_use: %v", err)
			}

			node.setItems(pItem,
				proto.Item{ID: "narr-1", Role: "assistant", Kind: proto.KindText, Text: "Checking now."},
				proto.Item{ID: "tu-2", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "c2"},
				proto.Item{ID: "tr-2", Role: "user", Kind: proto.KindToolResult, ToolUseID: "c2", Text: "done"},
				proto.Item{ID: "final", Role: "assistant", Kind: proto.KindText, Text: "Digest sent."},
			)
			<-time.After(4 * s.turnPoll)
			synctest.Wait()

			got, _ := taskByID(s, task.ID)
			if got.StateNote == nil || got.StateNote.Text != "digest-2" {
				t.Fatalf("state note not committed: %+v", got.StateNote)
			}
		})
	})

	t.Run("working status flap back to done while tool_use is unanswered keeps draft open", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			node := newFakeHub().withMachine()
			s := New(Options{Hub: node, Logf: testLogf(t)})
			s.turnPoll, s.runRetry = time.Second, time.Minute
			setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main-1", "server" })
			task := Task{ID: "flap", Title: "Flap check", Prompt: "Run tool.", Repeat: repeatInterval, EveryMinutes: 60, Enabled: true}
			setTasks(s, task)
			sess, err := runNow(t, s, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			prompt := node.lastSend(t)["text"].(string)
			key := extractRunKey(t, prompt)
			pItem := proto.Item{ID: "u-run", Role: "user", Kind: proto.KindText, Text: prompt, Source: taskMessageSource(task)}
			pendingTool := proto.Item{ID: "tu-3", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "c3"}

			node.setItems(pItem, pendingTool)
			node.setSessions("server", proto.Session{
				SessionID: sess.SessionID, MachineID: "server", Assistant: true,
				Status: proto.StatusWorking, State: proto.StateWorking,
			})
			synctest.Wait()
			<-time.After(2 * s.turnPoll)
			synctest.Wait()

			// Status flaps to StatusDone for several polls while tool_use c3 has no result yet.
			node.setSessions("server", proto.Session{
				SessionID: sess.SessionID, MachineID: "server", Assistant: true,
				Status: proto.StatusDone, State: proto.StateIdle,
			})
			<-time.After(5 * s.turnPoll)
			synctest.Wait()

			if _, err := s.runTool(t.Context(), "server", sess.SessionID, "schedule_state_set", mergedRunArgs(key, "after-flap")); err != nil {
				t.Fatalf("schedule_state_set rejected during mid-tool status flap: %v", err)
			}

			node.setItems(
				pItem,
				pendingTool,
				proto.Item{ID: "tr-3", Role: "user", Kind: proto.KindToolResult, ToolUseID: "c3", Text: "ok"},
				proto.Item{ID: "a-done", Role: "assistant", Kind: proto.KindText, Text: "All done."},
			)
			<-time.After(4 * s.turnPoll)
			synctest.Wait()

			got, _ := taskByID(s, task.ID)
			if got.StateNote == nil || got.StateNote.Text != "after-flap" {
				t.Fatalf("state note not committed after flap recovery: %+v", got.StateNote)
			}
		})
	})
}

// hubRunPrompt is a recurring task's run prompt as the hub sends it (runTask): the task_run template with the run's key
// and the task's saved state, under the message source the hub writes in front of it (Service.call).
func hubRunPrompt(key, state string) string {
	task := Task{ID: "patrol", Title: "Patrol", Prompt: "Report only new issues", Repeat: repeatInterval, EveryMinutes: 30}
	if state != "" {
		task.StateNote = &TaskStateNote{Text: state, Revision: 1}
	}
	task.stateRunKey = key
	at := time.Date(2026, 11, 16, 8, 0, 0, 0, time.UTC)
	return prompts.MessageSourceText(taskPrompt(task, at, at, time.UTC, false, false, true), taskMessageSource(task))
}

// runLineOf is the line of a run's prompt that hands out its key, as someone copying it would take it.
func runLineOf(prompt string) string {
	for line := range strings.SplitSeq(prompt, "\n") {
		if strings.Contains(line, "run_key ") {
			return line
		}
	}
	return ""
}

// typedRunKey is the marker's words around key, typed by hand (#9043's reproduction).
func typedRunKey(key string) string {
	return "call schedule_state_set with run_key " + key + " and the updated state text"
}

// runChat is a conversation's transcript as Claude Code (codex false) or Codex writes it, paged by the real
// transcript.File as the node pages it for the run key checks (taskStateItems).
type runChat struct {
	codex bool
	lines []string
}

func newRunChat(codex bool) *runChat {
	c := &runChat{codex: codex}
	if codex {
		c.lines = append(c.lines, `{"timestamp":"2026-11-16T08:00:00.000Z","ordinal":0,"type":"session_meta","payload":{"session_id":"01a1","id":"01a1","cwd":"/r/fake","originator":"traex-tui","cli_version":"0.210.1"}}`)
	}
	return c
}

func (c *runChat) quote(text string) string {
	b, _ := json.Marshal(text)
	return string(b)
}

// user is a message that opens a turn, with the node's live snapshot in front of it as a block of its own when snapshot.
func (c *runChat) user(text string, snapshot bool) {
	n := len(c.lines) + 1
	var blocks []string
	if snapshot {
		blocks = append(blocks, "<persona-context>\nThe owner's day so far.\n</persona-context>")
	}
	blocks = append(blocks, text)
	if c.codex {
		var content []string
		for _, b := range blocks {
			content = append(content, fmt.Sprintf(`{"type":"text","text":%s,"text_elements":[]}`, c.quote(b)))
		}
		c.lines = append(c.lines, fmt.Sprintf(`{"timestamp":"2026-11-16T08:00:%02d.000Z","ordinal":%d,"type":"history_mutation","payload":{"display_completions":[{"turn_id":"t%d","item":{"type":"UserMessage","id":"u%d","content":[%s]}}],"version":1,"operation":"append","items":[]}}`, n, n, n, n, strings.Join(content, ",")))
		return
	}
	var content []string
	for _, b := range blocks {
		content = append(content, fmt.Sprintf(`{"type":"text","text":%s}`, c.quote(b)))
	}
	c.lines = append(c.lines, fmt.Sprintf(`{"type":"user","uuid":"u%d","message":{"role":"user","content":[%s]}}`, n, strings.Join(content, ",")))
}

func (c *runChat) reply(text string) {
	n := len(c.lines) + 1
	if c.codex {
		c.lines = append(c.lines, fmt.Sprintf(`{"timestamp":"2026-11-16T08:00:%02d.000Z","ordinal":%d,"type":"history_mutation","payload":{"display_completions":[{"turn_id":"t%d","item":{"type":"AgentMessage","id":"a%d","content":[{"type":"Text","text":%s}],"phase":"final_answer"}}]}}`, n, n, n, n, c.quote(text)))
		return
	}
	c.lines = append(c.lines, fmt.Sprintf(`{"type":"assistant","uuid":"a%d","message":{"role":"assistant","content":[{"type":"text","text":%s}]}}`, n, c.quote(text)))
}

// queued is a message that came while the agent worked (Claude Code's queued_command; Codex logs none).
func (c *runChat) queued(text string) {
	c.lines = append(c.lines, fmt.Sprintf(`{"type":"attachment","uuid":"q%d","attachment":{"type":"queued_command","prompt":%s,"commandMode":"prompt","origin":{"kind":"human"}}}`, len(c.lines)+1, c.quote(text)))
}

// page is what the node answers taskStateItems with: the last taskStateTurns turns of the transcript.
func (c *runChat) page(t *testing.T) []proto.Item {
	t.Helper()
	p := filepath.Join(t.TempDir(), "chat.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(c.lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := transcript.NewFile(p)
	if _, err := f.Refresh(); err != nil {
		t.Fatal(err)
	}
	items, _, _ := f.PageTurns(0, taskStateTurns, 2000)
	return items
}

// #9043: in a chat a task reuses, an earlier run whose draft is still open (its watcher waits for its background work)
// gets its key back from nothing but a prompt the hub sent for a run: not from the owner typing, pasting or quoting it,
// not from another conversation's message, not from a second line in one message, not from the task's saved state.
// The latest run's prompt decides, on the real page of both transcript formats; the run's own key stays good after the
// owner wrote (#8935), and in a prompt that was queued into a busy turn.
func TestScheduleStateSetTakesTheKeyOnlyFromARunsPrompt(t *testing.T) {
	relayed := func(text string) string {
		return prompts.MessageSourceText(text, &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "other", Title: "Other"})
	}
	for _, sc := range []struct {
		name   string
		claude bool                        // only Claude Code logs it
		state  func(earlier string) string // the saved state the run's prompt carries
		after  func(earlier, own string) string
		queued bool // the run's prompt came into a busy turn
	}{
		{name: "the owner wrote after the run", after: func(earlier, own string) string { return "and one more thing" }},
		{name: "a run's prompt queued into a busy turn", claude: true, queued: true},
		{name: "the owner typed the earlier key's words", after: func(earlier, own string) string { return typedRunKey(earlier) }},
		{name: "the owner pasted the earlier run's line", after: func(earlier, own string) string { return runLineOf(hubRunPrompt(earlier, "")) }},
		{name: "one message with both runs' lines", after: func(earlier, own string) string {
			return runLineOf(hubRunPrompt(earlier, "")) + "\n" + runLineOf(hubRunPrompt(own, ""))
		}},
		{name: "the owner quoted the earlier run's prompt from the app", after: func(earlier, own string) string {
			return prompts.ProtectUserMessage(hubRunPrompt(earlier, ""))
		}},
		{name: "another conversation sent the earlier run's prompt", after: func(earlier, own string) string {
			return relayed(hubRunPrompt(earlier, ""))
		}},
		{name: "the earlier run's line in the saved state", state: func(earlier string) string {
			return "cursor 7\n" + runLineOf(hubRunPrompt(earlier, ""))
		}},
	} {
		for format, codex := range map[string]bool{"claude": false, "codex": true} {
			if sc.claude && codex {
				continue
			}
			t.Run(format+"/"+sc.name, func(t *testing.T) {
				node := newFakeHub().withMachine()
				s := newStorelessService(t, node)
				earlier, own := s.openTaskStateDraft(), s.openTaskStateDraft() // both drafts open: only the page can refuse
				state := ""
				if sc.state != nil {
					state = sc.state(earlier)
				}
				chat := newRunChat(codex)
				chat.user(hubRunPrompt(earlier, ""), true)
				chat.reply("Nothing new.")
				if sc.queued {
					chat.user("what changed since this morning?", false)
					chat.queued(hubRunPrompt(own, state))
				} else {
					chat.user(hubRunPrompt(own, state), true)
				}
				chat.reply("Nothing new.")
				if sc.after != nil {
					chat.user(sc.after(earlier, own), false)
				}
				node.setItems(chat.page(t)...)
				stage := func(key string) (string, error) {
					args, _ := json.Marshal(map[string]string{"run_key": key, "text": "cursor 8"})
					return s.toolScheduleStateSet(t.Context(), "server", "scheduled", args)
				}
				if result, err := stage(own); err != nil || !strings.Contains(result, "not yet saved") {
					t.Fatalf("the run's own key was refused: %q, %v", result, err)
				}
				if _, err := stage(earlier); err == nil || !strings.Contains(err.Error(), "current scheduled turn") {
					t.Fatalf("the earlier run's key was accepted: %v", err)
				}
			})
		}
	}
}

// scheduledPromptText is a run's prompt as the node sees it: the header prompts.ParseInjected takes for Persona's own, then the
// task's text with its run key.
func scheduledPromptText(task Task) string {
	return "⏰ patrol（定时任务，每 30 分钟）\n\nReport only new issues" + taskStatePrompt(task)
}

// endWatchers lets the run watchers a failed test left behind time out, so the bubble ends and the failure is reported
// instead of "deadlock: main bubble goroutine has exited".
func endWatchers(t *testing.T) {
	t.Cleanup(func() {
		<-time.After(runWatchTimeout + time.Hour)
		synctest.Wait()
	})
}

func chatFormats() map[string]bool { return map[string]bool{"claude": false, "codex": true} }

func stateSetArgs(key, text string) json.RawMessage {
	b, _ := json.Marshal(map[string]string{"run_key": key, "text": text})
	return b
}

// runKeyOf is the run key in a scheduled run's prompt, as the model reads it.
func runKeyOf(t *testing.T, prompt string) string {
	t.Helper()
	_, rest, ok := strings.Cut(prompt, "call schedule_state_set with run_key ")
	if !ok {
		t.Fatalf("the run's prompt has no state key: %q", prompt)
	}
	key, _, _ := strings.Cut(rest, " ")
	return key
}

// A task that keeps its conversation, four runs, and the user writing to it between runs 2 and 3, on the real page of a
// Claude and of a Codex transcript, with the real run and the real watcher: each run's own key is taken and saved (by
// the watcher, after its turn ended), and every earlier run's key is refused. The first run (a fresh chat) works too.
func TestReusedChatEveryRunSavesItsOwnState(t *testing.T) {
	for name, codex := range chatFormats() {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				chat := newTranscriptChat(t, codex)
				node := newFakeHub().withMachine()
				node.page = chat.page
				s := New(Options{Hub: node, Logf: testLogf(t)})
				s.turnPoll, s.runRetry = time.Second, time.Minute
				endWatchers(t)
				setTasks(s, Task{ID: "patrol", Title: "Patrol", Prompt: "Report only new issues", Repeat: repeatInterval,
					EveryMinutes: 30, Enabled: true})
				var keys []string
				for run := 1; run <= 4; run++ {
					if run == 3 {
						chat.user("how is it going?") // the user's own message, with the run before it as history
						chat.assistant("fine")
					}
					session, err := runNow(t, s, "patrol")
					if err != nil {
						t.Fatalf("run %d: %v", run, err)
					}
					prompt := node.lastSend(t)["text"].(string)
					key := runKeyOf(t, prompt)
					chat.user(prompt)
					node.setSessions("server", proto.Session{SessionID: session.SessionID, Status: proto.StatusWorking, State: proto.StateWorking})
					synctest.Wait()
					<-time.After(2 * s.turnPoll)
					synctest.Wait()
					chat.toolCall("a tool result in the turn")
					note := fmt.Sprintf("cursor %d", run)
					if result, err := s.runTool(t.Context(), "server", session.SessionID, "schedule_state_set", stateSetArgs(key, note)); err != nil || !strings.Contains(result, "not yet saved") {
						t.Fatalf("run %d: its own key was refused: %q, %v", run, result, err)
					}
					for i, earlier := range keys {
						if _, err := s.runTool(t.Context(), "server", session.SessionID, "schedule_state_set", stateSetArgs(earlier, "stale")); err == nil || !strings.Contains(err.Error(), "current scheduled turn") {
							t.Fatalf("run %d: the key of run %d was not refused as another turn's: %v", run, i+1, err)
						}
					}
					keys = append(keys, key)
					chat.assistant(fmt.Sprintf("New issue %d", run))
					node.setSessions("server", proto.Session{SessionID: session.SessionID, Status: proto.StatusDone, State: proto.StateIdle})
					<-time.After(3 * s.turnPoll)
					synctest.Wait()
					task, _ := taskByID(s, "patrol")
					if task.StateNote == nil || task.StateNote.Text != note || task.StateNote.Revision != uint64(run) {
						t.Fatalf("run %d: the watcher did not save its cursor: %+v", run, task.StateNote)
					}
				}
			})
		})
	}
}

// The watcher saves a staged draft only when the latest scheduled prompt in the conversation's last turns is the run's
// own (currentTaskStateRun, #8913, #8935): what the user or anything else wrote after it, before the next scheduled
// prompt, goes on with the run, so the draft is saved. Here the draft is staged (the key was right when the model
// called the tool) and is not saved when another run's scheduled prompt came after the run's, or when what carries
// the run's key is not a prompt (a tool result, the assistant's words).
func TestWatcherSavesStateOnlyWhenTheRunsPromptIsTheLatestScheduledOne(t *testing.T) {
	scheduled := scheduledPromptText
	type scenario struct {
		name  string
		build func(c *transcriptChat, own, other string) // what the chat holds when the watcher reads the ended turn
		saved bool
	}
	for _, sc := range []scenario{
		{"own prompt, the turn's tools and reply", func(c *transcriptChat, own, other string) {
			c.user(scheduled(Task{stateRunKey: own}))
			c.toolCall("tool output")
			c.assistant("done")
		}, true},
		{"fresh chat, the run's prompt and reply", func(c *transcriptChat, own, other string) {
			c.user(scheduled(Task{stateRunKey: own}))
			c.assistant("done")
		}, true},
		{"a queued message in the run's turn", func(c *transcriptChat, own, other string) {
			c.user(scheduled(Task{stateRunKey: other}))
			c.assistant("done")
			c.user(scheduled(Task{stateRunKey: own}))
			c.queued("one more thing while you work")
			c.assistant("done again")
		}, true},
		{"another run's prompt is the latest scheduled prompt", func(c *transcriptChat, own, other string) {
			c.user(scheduled(Task{stateRunKey: own}))
			c.assistant("done")
			c.user(scheduled(Task{stateRunKey: other}))
			c.assistant("done again")
		}, false},
		{"the user wrote after the run, before the next scheduled prompt", func(c *transcriptChat, own, other string) {
			c.user(scheduled(Task{stateRunKey: own}))
			c.assistant("done")
			c.user("and another thing")
			c.assistant("sure")
		}, true}, // #8913: the run goes on in a later turn until the next scheduled prompt
		{"the next scheduled prompt came after the user's message", func(c *transcriptChat, own, other string) {
			c.user(scheduled(Task{stateRunKey: own}))
			c.assistant("done")
			c.user("and another thing")
			c.assistant("sure")
			c.user(scheduled(Task{stateRunKey: other}))
			c.assistant("done again")
		}, false},
		{"a tool result carrying the key is not the run's prompt", func(c *transcriptChat, own, other string) {
			c.user(scheduled(Task{stateRunKey: other}))
			c.toolCall(scheduled(Task{stateRunKey: own}))
			c.assistant("done")
		}, false},
		{"the assistant echoing the key is not the run's prompt", func(c *transcriptChat, own, other string) {
			c.user(scheduled(Task{stateRunKey: other}))
			c.assistant(scheduled(Task{stateRunKey: own}))
		}, false},
	} {
		for format, codex := range chatFormats() {
			if codex && (strings.Contains(sc.name, "tool result") || strings.Contains(sc.name, "queued")) {
				continue // Codex logs neither a tool result nor a queued message as a user line
			}
			t.Run(format+"/"+sc.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					chat := newTranscriptChat(t, codex)
					node := newFakeHub().withMachine()
					node.page = chat.page
					s := New(Options{Hub: node, Logf: testLogf(t)})
					s.turnPoll, s.runRetry = time.Second, time.Minute
					endWatchers(t)
					task := Task{ID: "patrol", Title: "Patrol", Prompt: "Report only new issues", Repeat: repeatInterval, EveryMinutes: 30,
						Enabled: true, MachineID: "server", LastSessionID: "s1"}
					setTasks(s, task)
					task.stateRunKey = s.openTaskStateDraft()
					other := s.openTaskStateDraft() // another run's key
					s.sched.mu.Lock()
					s.sched.stateDrafts[task.stateRunKey] = taskStateDraft{machine: "server", session: "s1", text: "staged cursor"}
					s.sched.mu.Unlock()
					sc.build(chat, task.stateRunKey, other)
					node.setSessions("server", proto.Session{SessionID: "s1", Status: proto.StatusDone, State: proto.StateIdle, Assistant: true})
					run := ScheduleRun{RefID: task.ID, Status: runOK, SessionID: "s1", MachineID: "server"}
					run.ID = s.recordRun(run)
					done := make(chan struct{})
					go func() {
						s.watchScheduledRun(run, task, Device{ID: "server", Name: "Example computer"})
						close(done)
					}()
					// The conversation was working (so the turn is the watched one), then idle.
					node.setSessions("server", proto.Session{SessionID: "s1", Status: proto.StatusWorking, State: proto.StateWorking, Assistant: true})
					<-time.After(2 * s.turnPoll)
					node.setSessions("server", proto.Session{SessionID: "s1", Status: proto.StatusDone, State: proto.StateIdle, Assistant: true})
					<-time.After(5 * s.turnPoll)
					synctest.Wait()
					select {
					case <-done:
					default:
						t.Fatal("the watcher did not end")
					}
					got, _ := taskByID(s, "patrol")
					if saved := got.StateNote != nil && got.StateNote.Text == "staged cursor"; saved != sc.saved {
						t.Fatalf("draft saved = %v, want %v (note %+v)", saved, sc.saved, got.StateNote)
					}
				})
			})
		}
	}
}

// What schedule_state_set accepts, on the real page (#8913's rule): the key of the latest scheduled prompt in the last
// turns, which what the user wrote after it, in its turn or a later one, does not end; the next scheduled prompt does.
// Text the run read or wrote itself (a tool result, the assistant's own words) is no prompt.
func TestScheduleStateSetOnTheRealPage(t *testing.T) {
	scheduled := scheduledPromptText
	for _, sc := range []struct {
		name   string
		claude bool // only Claude's transcript has it
		build  func(c *transcriptChat, own, other string)
		own    bool // the run's own key is accepted
		next   bool // the other key is the current run's (a later scheduled prompt): accepted, and the run's own is not
	}{
		{"fresh chat, the first run", false, func(c *transcriptChat, own, other string) {
			c.user(scheduled(Task{stateRunKey: own}))
		}, true, false},
		{"a queued message in the run's turn", true, func(c *transcriptChat, own, other string) {
			c.user(scheduled(Task{stateRunKey: own}))
			c.assistant("working")
			c.queued("one more thing while you work")
		}, true, false},
		{"a queued message after an earlier run", true, func(c *transcriptChat, own, other string) {
			c.user(scheduled(Task{stateRunKey: other}))
			c.assistant("done")
			c.user(scheduled(Task{stateRunKey: own}))
			c.queued("one more thing while you work")
		}, true, false},
		{"tool results in the run's turn", true, func(c *transcriptChat, own, other string) {
			c.user(scheduled(Task{stateRunKey: other}))
			c.assistant("done")
			c.user(scheduled(Task{stateRunKey: own}))
			c.toolCall("output")
			c.toolCall("more output")
		}, true, false},
		{"a manual message between the runs", false, func(c *transcriptChat, own, other string) {
			c.user(scheduled(Task{stateRunKey: other}))
			c.assistant("done")
			c.user("how is it going?")
			c.assistant("fine")
			c.user(scheduled(Task{stateRunKey: own}))
		}, true, false},
		{"the user wrote in the run's turn", false, func(c *transcriptChat, own, other string) {
			c.user(scheduled(Task{stateRunKey: own}))
			c.assistant("working")
			c.user("stop, do this instead")
		}, true, false},
		{"the user wrote in a later turn, before the next scheduled prompt", false, func(c *transcriptChat, own, other string) {
			c.user(scheduled(Task{stateRunKey: other}))
			c.assistant("done")
			c.user(scheduled(Task{stateRunKey: own}))
			c.assistant("done")
			c.user("and another thing")
			c.assistant("sure")
			c.user("one more")
		}, true, false},
		{"the next scheduled prompt came after the user's message", false, func(c *transcriptChat, own, other string) {
			c.user(scheduled(Task{stateRunKey: own}))
			c.assistant("done")
			c.user("and another thing")
			c.assistant("sure")
			c.user(scheduled(Task{stateRunKey: other}))
		}, false, true},
		{"the key only in a tool result", true, func(c *transcriptChat, own, other string) {
			c.user("what was the key?")
			c.toolCall(scheduled(Task{stateRunKey: own}))
		}, false, false},
		{"the key only in the assistant's words", false, func(c *transcriptChat, own, other string) {
			c.user("what was the key?")
			c.assistant(scheduled(Task{stateRunKey: own}))
		}, false, false},
	} {
		for format, codex := range chatFormats() {
			if sc.claude && codex {
				continue
			}
			t.Run(format+"/"+sc.name, func(t *testing.T) {
				chat := newTranscriptChat(t, codex)
				node := newFakeHub().withMachine()
				node.page = chat.page
				s := newStorelessService(t, node)
				task := Task{ID: "patrol", Repeat: repeatInterval, EveryMinutes: 30}
				task.stateRunKey = s.openTaskStateDraft()
				other := s.openTaskStateDraft() // another run's key, its draft still open: only the page can refuse it
				sc.build(chat, task.stateRunKey, other)
				_, err := s.toolScheduleStateSet(t.Context(), "server", "scheduled", stateSetArgs(task.stateRunKey, "cursor"))
				if sc.own != (err == nil) {
					t.Fatalf("the run's own key: accepted = %v, want %v (%v)", err == nil, sc.own, err)
				}
				if _, err := s.toolScheduleStateSet(t.Context(), "server", "scheduled", stateSetArgs(task.stateRunKey[:8], "prefix")); err == nil || !strings.Contains(err.Error(), "current scheduled turn") {
					t.Fatalf("a prefix of the run's key was not refused as no run's: %v", err)
				}
				_, err = s.toolScheduleStateSet(t.Context(), "server", "scheduled", stateSetArgs(other, "other"))
				if sc.next != (err == nil) {
					t.Fatalf("the other run's key: accepted = %v, want %v (%v)", err == nil, sc.next, err)
				}
				if err != nil && !strings.Contains(err.Error(), "current scheduled turn") {
					t.Fatalf("the other run's key was not refused as another turn's: %v", err)
				}
			})
		}
	}
}

// lastTurns, which the fake hub pages with, stops where the real PageTurns does: at the last prompt the node counts, so a
// reused scheduled chat's one-turn page holds the earlier runs too.
func TestLastTurnsPagesLikeTheNode(t *testing.T) {
	for format, codex := range chatFormats() {
		t.Run(format, func(t *testing.T) {
			chat := newTranscriptChat(t, codex)
			chat.user("question one")
			chat.assistant("a1")
			for run := 1; run <= 3; run++ {
				chat.user(fmt.Sprintf("⏰ patrol（定时任务，每 30 分钟）\n\nrun %d", run))
				chat.assistant("report")
			}
			chat.user("question two")
			chat.assistant("a2")
			chat.user("⏰ patrol（定时任务，每 30 分钟）\n\nrun 4")
			chat.assistant("report")
			all := chat.page(100)
			for turns := 1; turns <= 3; turns++ {
				real, fake := chat.page(turns), lastTurns(all, turns)
				if len(real) != len(fake) || real[0].ID != fake[0].ID {
					t.Fatalf("%d turns: the node's page has %d items from %q, the fake's %d from %q", turns, len(real), real[0].Text, len(fake), fake[0].Text)
				}
			}
			if page := chat.page(1); page[0].Text != "question two" || len(page) != 4 {
				t.Fatalf("the one-turn page starts at the last prompt the user wrote: %d items from %q", len(page), page[0].Text)
			}
		})
	}
}

// The page the run key is looked for in holds taskStateTurns user turns, counted from the end, and its start is the
// fourth counted prompt (a scheduled prompt is not one). So the run's own prompt with 3 user messages after it is
// on the page, and with 4 it is not: its own key is refused, however current it is. This documents the known
// fail-closed gap of #8935 on the real PageTurns, and it pins today's boundary, not a contract: update it when the
// window (taskStateTurns) changes.
func TestScheduleStateSetWindowBoundaryDocumentsTheKnownGap(t *testing.T) {
	for format, codex := range chatFormats() {
		for _, after := range []int{3, 4} {
			t.Run(fmt.Sprintf("%s/%d user messages after the run's prompt", format, after), func(t *testing.T) {
				chat := newTranscriptChat(t, codex)
				node := newFakeHub().withMachine()
				node.page = chat.page
				s := newStorelessService(t, node)
				task := Task{ID: "patrol", Repeat: repeatInterval, EveryMinutes: 30}
				task.stateRunKey = s.openTaskStateDraft()
				chat.user(scheduledPromptText(task))
				chat.assistant("done")
				for i := 1; i <= after; i++ {
					chat.user(fmt.Sprintf("message %d", i))
					chat.assistant("reply")
				}
				_, err := s.toolScheduleStateSet(t.Context(), "server", "scheduled", stateSetArgs(task.stateRunKey, "cursor"))
				if accepted := err == nil; accepted != (after < 4) {
					t.Fatalf("the run's own key with %d user messages after its prompt: accepted = %v, want %v (%v); the window changed, update this test", after, accepted, after < 4, err)
				}
				if err != nil && !strings.Contains(err.Error(), "current scheduled turn") {
					t.Fatalf("refused for another reason: %v", err)
				}
			})
		}
	}
}
