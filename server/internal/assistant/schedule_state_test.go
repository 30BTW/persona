//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestTaskStateFreshRunStartsNewConversationWithSavedNote(t *testing.T) {
	node := newFakeHub().withMachine()
	s := New(Options{Hub: node, Logf: testLogf(t)})
	setTasks(s, schedule.Task{
		ID: "patrol", Title: "Patrol", Prompt: "Check for changes", Repeat: schedule.RepeatInterval,
		EveryMinutes: 30, Enabled: true, FreshEachRun: true,
		StateNote: &schedule.TaskStateNote{Text: "last issue #12", Revision: 1},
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
	s.schedule().RecordRun(schedule.ScheduleRun{RefID: "daily", Status: schedule.RunSkipped})
	s.schedule().RecordRun(schedule.ScheduleRun{RefID: "daily", Status: schedule.RunFailed, SessionID: "failed"})
	assertScheduleStored(t, s, store)
	restarted := newServiceOn(t, newFakeHub(), store)
	task, ok := taskByID(restarted, "daily")
	if !ok || !task.FreshEachRun || task.StateNote == nil || task.StateNote.Text != "last issue #12" || task.StateNote.Revision != 1 {
		t.Fatalf("reloaded state: %+v", task)
	}
}

func TestTaskStateDiscardsDraftWhenPreviousRunIsBusy(t *testing.T) {
	node := readyHub()
	node.setSessions("server", proto.Session{SessionID: "busy", Status: proto.StatusWorking, State: proto.StateWorking})
	s := newStorelessService(t, node)
	task := schedule.Task{ID: "patrol", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true, FreshEachRun: true,
		RunMachineID: "server", RunSessionID: "busy", RunLauncher: "claude"}
	sc := setTasks(s, task)
	now := time.Now()
	for _, manual := range []bool{false, true} {
		if _, err := s.schedule().RunTask(task, now, now, manual, false); !errors.Is(err, schedule.ErrTaskBusy) {
			t.Fatalf("manual=%v: run did not skip the busy chat: %v", manual, err)
		}
		sc.Mu.Lock()
		drafts := len(sc.StateDrafts)
		sc.Mu.Unlock()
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
		s.schedule().SetTurnPoll(time.Second)
		s.runRetry = time.Minute
		setTasks(s, schedule.Task{
			ID: "patrol", Title: "Patrol", Prompt: "Report only new issues", Repeat: schedule.RepeatInterval,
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
			<-time.After(2 * s.schedule().TurnPoll())
			synctest.Wait()
			note := fmt.Sprintf("last reported #%d", issue)
			args, _ := json.Marshal(map[string]string{"run_key": key, "text": note})
			if _, err := s.runTool(t.Context(), "server", session.SessionID, "schedule_state_set", args); err != nil {
				t.Fatal(err)
			}
			staged, _ := taskByID(s, "patrol")
			if staged.StateNote.Rev() != uint64(issue-101) {
				t.Fatal("a working turn committed its draft")
			}
			node.setItems(user, proto.Item{ID: "report", Role: "assistant", Kind: proto.KindText, Text: fmt.Sprintf("New issue #%d", issue)})
			node.setSessions("server", proto.Session{SessionID: session.SessionID, Status: proto.StatusDone, State: proto.StateIdle})
			<-time.After(3 * s.schedule().TurnPoll())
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
	before := len(s.schedule().TasksView(t.Context(), nil))
	attestScheduleOwner(t, s, "server", "main")
	if _, err := s.schedule().ToolScheduleFollowup(t.Context(), "server", "main", json.RawMessage(
		`{"title":"Public issue patrol","prompt":"Report only changes","every":"30m","user_requested":true}`,
	)); err != nil {
		t.Fatal(err)
	}
	tasks := s.schedule().TasksView(t.Context(), nil)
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
		s.schedule().SetTurnPoll(time.Second)
		s.runRetry = time.Minute
		setTasks(s, schedule.Task{ID: "patrol", Title: "Patrol", Prompt: "Report only new issues", Repeat: schedule.RepeatInterval, EveryMinutes: 120, Enabled: true})
		earlier := schedule.Task{ID: "patrol", Repeat: schedule.RepeatInterval}
		earlier.StateRunKey = s.schedule().OpenTaskStateDraft()
		elsewhere := s.schedule().OpenTaskStateDraft() // a run in another conversation: its prompt is not here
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
			{ID: "earlier", Role: "user", Kind: proto.KindText, Text: hubRunPrompt(earlier.StateRunKey, "")},
			{ID: "earlier-report", Role: "assistant", Kind: proto.KindText, Text: "New issue #100"},
			{ID: "run", Role: "user", Kind: proto.KindText, Text: prompt},
			{ID: "launch", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Agent", ToolUseID: "toolu_a1"},
			{ID: "launched", Role: "user", Kind: proto.KindToolResult, ToolUseID: "toolu_a1",
				Text: "Async agent launched successfully. (This tool result is internal metadata.)\nagentId: a1 (internal ID)"},
		}
		node.setItems(items...)
		node.setSessions("server", working)
		synctest.Wait()
		<-time.After(2 * s.schedule().TurnPoll())
		synctest.Wait()

		// The turn ends; the subagent runs on.
		items = append(items, proto.Item{ID: "wait", Role: "assistant", Kind: proto.KindText, Text: "Waiting for the subagent."})
		node.setItems(items...)
		node.setSessions("server", idle)
		<-time.After(20 * s.schedule().TurnPoll())
		synctest.Wait()
		s.schedule().SchedState().Mu.Lock()
		_, open := s.schedule().SchedState().StateDrafts[key]
		s.schedule().SchedState().Mu.Unlock()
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
		<-time.After(6 * s.schedule().TurnPoll()) // idle again in between: the subagent has not reported back, the run goes on
		synctest.Wait()
		items = append(items, proto.Item{ID: "notice", Role: "system", Kind: proto.KindNotice, Wake: true, Text: "subagent finished",
			Task: &proto.TaskNote{Kind: "agent", Status: "completed", TaskID: "a1", ToolUseID: "toolu_a1"}})
		node.setItems(items...)
		node.setSessions("server", working)
		synctest.Wait()

		if _, err := stage(earlier.StateRunKey, "stale"); err == nil || !strings.Contains(err.Error(), "current scheduled turn") {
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
		<-time.After(4 * s.schedule().TurnPoll())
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
		s.schedule().SetTurnPoll(time.Second)
		s.runRetry = time.Minute
		setTasks(s, schedule.Task{ID: "patrol", Title: "Patrol", Prompt: "Report only new issues", Repeat: schedule.RepeatInterval, EveryMinutes: 120, Enabled: true})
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
		<-time.After(2 * s.schedule().TurnPoll())
		synctest.Wait()
		args, _ := json.Marshal(map[string]string{"run_key": key, "text": "cursor 7"})
		if _, err := s.runTool(t.Context(), "server", session.SessionID, "schedule_state_set", args); err != nil {
			t.Fatal(err)
		}
		node.setItems(append(items, proto.Item{ID: "done", Role: "assistant", Kind: proto.KindText, Text: "Done; the command runs on."})...)
		node.setSessions("server", proto.Session{SessionID: session.SessionID, Assistant: true, Status: proto.StatusDone, State: proto.StateUnread})
		<-time.After(4 * s.schedule().TurnPoll())
		synctest.Wait()
		if task, _ := taskByID(s, "patrol"); task.StateNote == nil || task.StateNote.Text != "cursor 7" {
			t.Fatalf("a run that staged before its stop was not saved at the stop: %+v", task.StateNote)
		}
	})
}

func TestScheduledWatchStaysOpenDuringMidTurnItems(t *testing.T) {
	startWatch := func(t *testing.T, task schedule.Task, prep func(*fakeHub)) (*Service, *fakeHub, proto.Session, string, proto.Item) {
		t.Helper()
		node := newFakeHub().withMachine()
		if prep != nil {
			prep(node)
		}
		s := New(Options{Hub: node, Logf: testLogf(t)})
		s.schedule().SetTurnPoll(time.Second)
		s.runRetry = time.Minute
		setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main-1", "server" })
		setTasks(s, task)
		sess, err := runNow(t, s, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		prompt := node.lastSend(t)["text"].(string)
		pItem := proto.Item{ID: "u-run", Role: "user", Kind: proto.KindText, Text: prompt, Source: schedule.TaskMessageSource(task), TS: time.Now()}
		return s, node, sess, extractRunKey(t, prompt), pItem
	}

	t.Run("mid-turn tool_use thinking and system items with stale done status", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			task := schedule.Task{ID: "evening", Title: "Evening review", Prompt: "Collect updates.", Repeat: schedule.RepeatDaily, Time: "20:00", Enabled: true, MachineID: "server", SessionID: "reused"}
			s, node, sess, key, pItem := startWatch(t, task, func(node *fakeHub) {
				node.known["reused"] = true
				node.setSessions("server", proto.Session{SessionID: "reused", MachineID: "server", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle, Cwd: "/tmp/work"})
				node.setItems(proto.Item{ID: "prev", Role: "assistant", Kind: proto.KindText, Text: "prior run"})
			})
			node.setItems(pItem, proto.Item{ID: "sys-1", Role: "system", Kind: "system", Text: "session ready"})
			synctest.Wait()
			<-time.After(3 * s.schedule().TurnPoll())
			node.setItems(pItem, proto.Item{ID: "th-1", Role: "assistant", Kind: proto.KindThinking, Text: "checking"})
			<-time.After(3 * s.schedule().TurnPoll())
			node.setItems(pItem, proto.Item{ID: "tu-1", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "c1"})
			<-time.After(4 * s.schedule().TurnPoll())
			synctest.Wait()
			if _, err := s.runTool(t.Context(), "server", sess.SessionID, "schedule_state_set", mergedRunArgs(key, "cursor-v2")); err != nil {
				t.Fatalf("schedule_state_set rejected while turn was running tools: %v", err)
			}
			node.setItems(pItem,
				proto.Item{ID: "tu-1", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "c1"},
				proto.Item{ID: "tr-1", Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: "ok"},
				proto.Item{ID: "a-final", Role: "assistant", Kind: proto.KindText, Text: "Summary ready."},
			)
			<-time.After(4 * s.schedule().TurnPoll())
			synctest.Wait()
			if got, _ := taskByID(s, task.ID); got.StateNote == nil || got.StateNote.Text != "cursor-v2" || got.StateNote.Revision != 1 {
				t.Fatalf("state note not committed after stale-status turn finished: %+v", got.StateNote)
			}
		})
	})

	t.Run("mid-turn narration text before tool_use does not end watch on first poll", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			task := schedule.Task{ID: "digest", Title: "Digest", Prompt: "Build digest.", Repeat: schedule.RepeatInterval, EveryMinutes: 60, Enabled: true}
			s, node, sess, key, pItem := startWatch(t, task, func(node *fakeHub) {
				node.setSessions("server", proto.Session{SessionID: "s1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/tmp/work"})
			})
			node.setItems(pItem, proto.Item{ID: "narr-1", Role: "assistant", Kind: proto.KindText, Text: "Checking now."})
			synctest.Wait()
			<-time.After(s.schedule().TurnPoll())
			node.setItems(pItem,
				proto.Item{ID: "narr-1", Role: "assistant", Kind: proto.KindText, Text: "Checking now."},
				proto.Item{ID: "tu-2", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "c2"},
			)
			<-time.After(3 * s.schedule().TurnPoll())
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
			<-time.After(4 * s.schedule().TurnPoll())
			synctest.Wait()
			if got, _ := taskByID(s, task.ID); got.StateNote == nil || got.StateNote.Text != "digest-2" {
				t.Fatalf("state note not committed: %+v", got.StateNote)
			}
		})
	})

	t.Run("working status flap back to done while tool_use is unanswered keeps draft open", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			task := schedule.Task{ID: "flap", Title: "Flap check", Prompt: "Run tool.", Repeat: schedule.RepeatInterval, EveryMinutes: 60, Enabled: true}
			s, node, sess, key, pItem := startWatch(t, task, nil)
			pendingTool := proto.Item{ID: "tu-3", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "c3"}
			node.setItems(pItem, pendingTool)
			node.setSessions("server", proto.Session{SessionID: sess.SessionID, MachineID: "server", Assistant: true, Status: proto.StatusWorking, State: proto.StateWorking})
			synctest.Wait()
			<-time.After(2 * s.schedule().TurnPoll())
			node.setSessions("server", proto.Session{SessionID: sess.SessionID, MachineID: "server", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle})
			<-time.After(5 * s.schedule().TurnPoll())
			synctest.Wait()
			if _, err := s.runTool(t.Context(), "server", sess.SessionID, "schedule_state_set", mergedRunArgs(key, "after-flap")); err != nil {
				t.Fatalf("schedule_state_set rejected during mid-tool status flap: %v", err)
			}
			node.setItems(pItem, pendingTool, proto.Item{ID: "tr-3", Role: "user", Kind: proto.KindToolResult, ToolUseID: "c3", Text: "ok"}, proto.Item{ID: "a-done", Role: "assistant", Kind: proto.KindText, Text: "All done."})
			<-time.After(4 * s.schedule().TurnPoll())
			synctest.Wait()
			if got, _ := taskByID(s, task.ID); got.StateNote == nil || got.StateNote.Text != "after-flap" {
				t.Fatalf("state note not committed after flap recovery: %+v", got.StateNote)
			}
		})
	})

	t.Run("parallel tool batch trailing tool_result auto-compaction and stillEnded turn_duration race", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var pageMu sync.Mutex
			var pageItems []proto.Item
			var injectTurnDuration bool
			setPage := func(items []proto.Item, armRace bool) {
				pageMu.Lock()
				pageItems = slices.Clone(items)
				injectTurnDuration = armRace
				pageMu.Unlock()
			}
			task := schedule.Task{ID: "patrol", Title: "Patrol", Prompt: "Check status.", Repeat: schedule.RepeatInterval, EveryMinutes: 60, Enabled: true}
			s, _, sess, key, pItem := startWatch(t, task, func(node *fakeHub) {
				node.page = func(turns int) []proto.Item {
					pageMu.Lock()
					defer pageMu.Unlock()
					out := slices.Clone(pageItems)
					if injectTurnDuration && turns == schedule.TaskStateTurns {
						injectTurnDuration = false
						pageItems = append(pageItems, proto.Item{ID: "td-1", Role: "system", Kind: schedule.TurnDurationKind})
					}
					return out
				}
			})
			working := proto.Session{SessionID: sess.SessionID, MachineID: "server", Assistant: true, Status: proto.StatusWorking, State: proto.StateWorking}
			done := proto.Session{SessionID: sess.SessionID, MachineID: "server", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle}
			// 1. Working -> Done flap right after a parallel tool batch's tool_results land.
			batch := []proto.Item{
				pItem,
				{ID: "tu-a", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "a"},
				{ID: "tu-b", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Read", ToolUseID: "b"},
				{ID: "tr-a", Role: "user", Kind: proto.KindToolResult, ToolUseID: "a", Text: "ok"},
				{ID: "tr-b", Role: "user", Kind: proto.KindToolResult, ToolUseID: "b", Text: "ok"},
			}
			setPage(batch, false)
			s.hub.(*fakeHub).setSessions("server", working)
			synctest.Wait()
			<-time.After(2 * s.schedule().TurnPoll())
			s.hub.(*fakeHub).setSessions("server", done)
			<-time.After(5 * s.schedule().TurnPoll())
			// 2. Mid-turn auto-compaction (CompactionRunning then boundary+summary with Done status for 5 polls).
			compacting := done
			compacting.Compaction = &proto.Compaction{State: proto.CompactionRunning}
			s.hub.(*fakeHub).setSessions("server", compacting)
			<-time.After(4 * s.schedule().TurnPoll())
			compacted := append(slices.Clone(batch),
				proto.Item{ID: "cb-1", Role: "system", Kind: proto.KindNotice, Text: transcript.CompactedNotice, Compact: &proto.Compact{Trigger: "auto"}},
				proto.Item{ID: "cs-1", Role: "system", Kind: proto.KindNotice, Text: transcript.CompactSummaryNotice},
			)
			setPage(compacted, false)
			s.hub.(*fakeHub).setSessions("server", done)
			<-time.After(5 * s.schedule().TurnPoll())
			synctest.Wait()
			if _, err := s.runTool(t.Context(), "server", sess.SessionID, "schedule_state_set", mergedRunArgs(key, "cursor-post-compact")); err != nil {
				t.Fatalf("schedule_state_set rejected after tool_result/compaction: %v", err)
			}
			if _, err := s.runTool(t.Context(), "server", sess.SessionID, "schedule_run_quiet", json.RawMessage(`{"summary":"nothing new"}`)); err != nil {
				t.Fatalf("schedule_run_quiet rejected after auto-compaction: %v", err)
			}
			// 3. Final reply lands; turn_duration arrives right between taskStateItems and stillEnded.
			withQuiet := append(slices.Clone(compacted),
				proto.Item{ID: "tu-q", Role: "assistant", Kind: proto.KindToolUse, ToolName: "mcp__persona__schedule_run_quiet", ToolUseID: "q"},
				proto.Item{ID: "tr-q", Role: "user", Kind: proto.KindToolResult, ToolUseID: "q", Text: `{"quiet":true}`},
				proto.Item{ID: "a-final", Role: "assistant", Kind: proto.KindText, Text: "Nothing new."},
			)
			setPage(withQuiet, true)
			<-time.After(8 * s.schedule().TurnPoll())
			synctest.Wait()
			if got, _ := taskByID(s, task.ID); got.StateNote == nil || got.StateNote.Text != "cursor-post-compact" {
				t.Fatalf("staged state not committed across turn_duration race: %+v", got.StateNote)
			}
			if _, runs := scheduleState(s); len(runs) == 0 || !runs[len(runs)-1].Quiet {
				t.Fatalf("quiet run not recorded after auto-compaction: %+v", runs)
			}
		})
	})
}

// hubRunPrompt is a recurring task's run prompt as the hub sends it (runTask): the task_run template with the run's key
// and the task's saved state, under the message source the hub writes in front of it (Service.call).
func hubRunPrompt(key, state string) string {
	task := schedule.Task{ID: "patrol", Title: "Patrol", Prompt: "Report only new issues", Repeat: schedule.RepeatInterval, EveryMinutes: 30}
	if state != "" {
		task.StateNote = &schedule.TaskStateNote{Text: state, Revision: 1}
	}
	task.StateRunKey = key
	at := time.Date(2026, 11, 16, 8, 0, 0, 0, time.UTC)
	return prompts.MessageSourceText(schedule.TaskPrompt(task, at, at, time.UTC, false, false, true), schedule.TaskMessageSource(task))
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
	items, _, _ := f.PageTurns(0, schedule.TaskStateTurns, 2000)
	return items
}

// endWatchers lets the run watchers a failed test left behind time out, so the bubble ends and the failure is reported
// instead of "deadlock: main bubble goroutine has exited".
func endWatchers(t *testing.T) {
	t.Cleanup(func() {
		<-time.After(schedule.RunWatchTimeout + time.Hour)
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
				s.schedule().SetTurnPoll(time.Second)
				s.runRetry = time.Minute
				endWatchers(t)
				setTasks(s, schedule.Task{ID: "patrol", Title: "Patrol", Prompt: "Report only new issues", Repeat: schedule.RepeatInterval,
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
					<-time.After(2 * s.schedule().TurnPoll())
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
					<-time.After(3 * s.schedule().TurnPoll())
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
