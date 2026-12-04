//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestTaskDoneSourceSurvivesTranscriptParsing(t *testing.T) {
	for _, wrapped := range []bool{true, false} {
		t.Run(map[bool]string{true: "rendered envelope", false: "context stripped"}[wrapped], func(t *testing.T) {
			s, f := newTaskService(t)
			todo := startedTask(t, s, f)
			ctx := context.Background()
			s.superviseTodo(ctx, todo.ID, "conv1", []string{"Login test passes"}, 0)
			s.taskWorking(ctx, "box", "s1", startRow{})
			text := prompts.RenderSideConversation("Did you handle a separate parser problem?")
			if !wrapped {
				text = "<persona-context>Source: another conversation.</persona-context>\n<persona-side-conversation />\nDid you handle a separate parser problem?"
			}
			line, _ := json.Marshal(map[string]any{"type": "user", "uuid": "synthetic-user", "message": map[string]any{"role": "user", "content": text}})
			items := transcript.ParseLine(1, line, &transcript.Meta{})
			if len(items) != 1 || !wrapped && strings.Contains(items[0].Text, "<persona-context") {
				t.Fatalf("unexpected parsed context: %+v", items)
			}
			items = append(items, proto.Item{Kind: proto.KindText, Role: "assistant", Text: "已告知另一会话：本会话未处理该问题"}) // i18n-ignore: synthetic regression answer
			f.setItems(items...)
			f.setSessions("box", proto.Session{MachineID: "box", SessionID: "s1", Status: proto.StatusDone})
			f.judge = `{"verdict":"done","reason":"The last reply answered the question"}`
			s.taskTurnEnded(ctx, "box", "s1")
			if todoNow(s, todo.ID).Supervision.State == reviewPending {
				t.Fatal("parsed side conversation incorrectly entered pending review")
			}
		})
	}
}

func TestTaskDonePreservesTurnSourceBeforeClipping(t *testing.T) {
	s, f := newTaskService(t)
	todo := startedTask(t, s, f)
	ask := strings.Repeat("a", 1200) + `<persona-context kind="side-conversation">Another task's question</persona-context>` + strings.Repeat("b", 1200)
	f.setItems(proto.Item{Kind: proto.KindText, Role: "user", From: "peer-agent", Text: ask},
		proto.Item{Kind: proto.KindText, Role: "assistant", Text: "Another session was informed; the task was not handled here."})
	replies, blocked, _ := s.taskReplies(context.Background(), todo)
	if !blocked || len(replies) != 1 || replies[0].From != "peer-agent" || replies[0].Source != "peer" {
		t.Fatalf("source lost: blocked=%v replies=%+v", blocked, replies)
	}
	if strings.Contains(replies[0].Ask, "side-conversation") {
		t.Fatal("fixture must clip the envelope away so metadata is essential")
	}
}

func TestTaskDoneSourceAllowsBackgroundWorkButKeepsQueuedPeer(t *testing.T) {
	for _, tc := range []struct {
		items       []proto.Item
		wantBlocked bool
	}{
		{items: []proto.Item{{Kind: proto.KindNotice, Role: "system", Wake: true}}},
		{items: []proto.Item{{Kind: proto.KindNotice, Role: "system", Task: &proto.TaskNote{}}}},
		{items: []proto.Item{{Kind: proto.KindNotice, Role: "user", Task: &proto.TaskNote{Kind: "shell"}}}},
		{items: []proto.Item{{Kind: proto.KindNotice, Role: "system", Injected: &proto.Injected{Kind: proto.InjectedSystem, State: "supervise"}}}, wantBlocked: true},
		{items: []proto.Item{{Kind: proto.KindText, Role: "user", Injected: &proto.Injected{Kind: proto.InjectedSystem, State: "inbox"}}}, wantBlocked: true},
		{items: []proto.Item{{Kind: proto.KindText, Role: "user", Injected: &proto.Injected{Kind: proto.InjectedFollowup, State: "wake"}}}},
		{items: []proto.Item{{Kind: proto.KindText, Role: "user", Text: prompts.RenderLimitFallbackContinue("English")}}},
		{items: []proto.Item{{Kind: proto.KindText, Role: "user", Injected: &proto.Injected{Kind: proto.InjectedFollowup, State: "limit_continue"}}, {Kind: proto.KindText, Role: "user", From: "peer-agent", Queued: true}}, wantBlocked: true},
		{items: []proto.Item{{Kind: proto.KindText, Role: "user", Text: "Continue the login fix"}, {Kind: proto.KindText, Role: "user", From: "peer-agent", Text: "Unrelated question", Queued: true}}, wantBlocked: true},
		{items: []proto.Item{{Kind: proto.KindNotice, Role: "system", Task: &proto.TaskNote{}}, {Kind: proto.KindText, Role: "user", From: "peer-agent", Text: "Unrelated question", Queued: true}}, wantBlocked: true},
	} {
		_, source := taskTurnSource(Todo{}, tc.items)
		if got := source != ""; got != tc.wantBlocked {
			t.Fatalf("blocked=%v, want %v: %+v", got, tc.wantBlocked, tc.items)
		}
	}
}

func TestTaskDonePromptsGolden(t *testing.T) {
	golden(t, "task_done", prompts.RenderTaskDone(prompts.TaskDone{Owner: "User"}))
	golden(t, "task_done.delivery", prompts.RenderTaskDone(prompts.TaskDone{Owner: "User", Delivery: true}))
	golden(t, "task_done.language", prompts.RenderTaskDone(prompts.TaskDone{Owner: "User", Language: "English"}))
	in := prompts.TaskDoneInput{Title: "Fix the login failure", Prompt: "Fix the login failure and test the correction.",
		Criteria: []string{"Login regression test passes"}, Replies: []prompts.TaskDoneReply{{Machine: "Computer", From: "peer-agent", Source: "peer",
			Ask: "Did this session fix the unrelated parser?", Text: "Another session was informed; this session did not handle that problem."}}}
	golden(t, "task_done.input", prompts.RenderTaskDoneInput(in))
}

func TestTaskDonePromptKeepsOriginalTaskWhenSourceWasLost(t *testing.T) {
	text := prompts.RenderTaskDoneInput(prompts.TaskDoneInput{Title: "Fix login", Prompt: "Fix and test login", Criteria: []string{"Login test passes"},
		Replies: []prompts.TaskDoneReply{{Machine: "Computer", Ask: "Answer an unrelated parser question", Text: "The question was answered."}}})
	for _, want := range []string{"Fix and test login", "Login test passes", "不替代原任务"} { // i18n-ignore: prompt contract
		if !strings.Contains(text, want) {
			t.Fatalf("input lacks %q: %s", want, text)
		}
	}
	if strings.Contains(text, "用户后来给它的要求") { // i18n-ignore: removed misleading prompt heading
		t.Fatal("an unknown source is still described as a later user requirement")
	}
	system := prompts.RenderTaskDone(prompts.TaskDone{Owner: "User"})
	if strings.Contains(system, "派活时的要求已经在之前几轮里处理过") || !strings.Contains(system, "不能推断原来的要求") { // i18n-ignore: prompt contract
		t.Fatal("new questions still implicitly complete the original task")
	}
}

func TestAutoDoneSkip(t *testing.T) {
	now := time.Now()
	reopened := now.Add(-time.Minute)
	for _, tc := range []struct {
		t      Todo
		work   time.Time
		worked bool
		want   string
	}{
		{Todo{}, now, true, "not_a_task"},
		{Todo{Origin: "c", DoneAt: &now}, now, true, "done"},
		{Todo{Origin: "c", ReopenedAt: &reopened}, now.Add(-2 * time.Minute), true, "reopened"},
		{Todo{Origin: "c", ReopenedAt: &reopened}, time.Time{}, false, "reopened"},
		{Todo{Origin: "c", ReopenedAt: &reopened}, now, true, ""},
		{Todo{Origin: "c"}, time.Time{}, false, ""},
	} {
		if got := autoDoneSkip(tc.t, tc.work, tc.worked); got != tc.want {
			t.Errorf("autoDoneSkip(%+v, worked %v) = %q, want %q", tc.t, tc.worked, got, tc.want)
		}
	}
}

func TestDoneSignals(t *testing.T) {
	for _, tc := range []struct {
		text      string
		pr, build bool
	}{
		{"PR https://github.com/o/r/pull/12 已合并", true, false},
		{"提了 https://github.com/o/r/pull/12，等 review", false, false},
		{"merged https://github.com/o/r/pull/12; TestFlight build 202611041200 is up", true, true},
		{"发了 TestFlight，构建号 1234", false, true},
		{"没有全改完", false, false},
	} {
		reply := doneReply(tc.text)
		reply.pr = "https://github.com/o/r/pull/12"
		got := doneSignals([]taskDoneReply{reply})
		if got.MergedPR != tc.pr || got.Build != tc.build {
			t.Errorf("doneSignals(%q) = %+v", tc.text, got)
		}
	}
	if s := clipMiddle(strings.Repeat("a", 10)+strings.Repeat("b", 10), 4); s != "aaaa\n…\nbbbb" {
		t.Fatalf("clipMiddle = %q", s)
	}
}

// A legacy task joins main supervision before its judgment is marked complete. If that ledger write fails, leaving the
// turn unjudged lets the same completed work retry and reach review after the store recovers instead of stranding it.
func TestLegacyDoneRetriesSupervisionAttachAfterStoreRecovery(t *testing.T) {
	st := &ledgerDown{DB: todoTestDB(t)}
	st.down.Store(true)
	s, _ := newQuietServiceOn(t, st)
	ctx := context.Background()
	todo, err := s.createTodo(ctx, "Legacy delivery", "", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	work := time.Now().UTC()
	if _, again := s.takeTurn(ctx, todo, turnRow(proto.StatusDone, 1, "delivered"), nil,
		turnClose{Key: "legacy-turn"}, true, work, turnDone); again {
		t.Fatal("the terminated test turn was already taken")
	}
	check := taskDoneCheck{Verdict: verdictDone, Reason: "delivered"}
	s.applyTaskDone(ctx, todo, work, true, check, nil)
	if e, ok := s.turnOf(ctx, todo.ID); !ok || e.Judged != nil {
		t.Fatalf("the turn was marked judged without its supervision ledger: %+v, %v", e, ok)
	}
	if cur := todoNow(s, todo.ID); cur.DoneAt != nil || cur.Supervision != nil {
		t.Fatalf("the failed attach changed the legacy task: %+v", cur)
	}

	st.down.Store(false)
	s.applyTaskDone(ctx, todo, work, true, check, nil)
	cur := todoNow(s, todo.ID)
	if cur.DoneAt != nil || cur.Supervision == nil || cur.Supervision.Supervisor != "conv1" || cur.Supervision.State != reviewPending {
		t.Fatalf("the recovered attach did not reach main review: %+v", cur)
	}
	if e, ok := s.turnOf(ctx, todo.ID); !ok || e.Judged == nil {
		t.Fatalf("the successful retry did not record its judgment: %+v, %v", e, ok)
	}
}

func TestLegacyDoneWaitsForMainBeforeJudgment(t *testing.T) {
	s, _ := newQuietService(t)
	ctx := context.Background()
	todo, err := s.createTodo(ctx, "Legacy delivery before main", "", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	work := time.Now().UTC()
	if _, again := s.takeTurn(ctx, todo, turnRow(proto.StatusDone, 1, "delivered"), nil,
		turnClose{Key: "legacy-turn-before-main"}, true, work, turnDone); again {
		t.Fatal("the terminated test turn was already taken")
	}
	setSettings(t, s, func(v *Settings) { v.Main = "" })
	check := taskDoneCheck{Verdict: verdictDone, Reason: "delivered"}
	s.applyTaskDone(ctx, todo, work, true, check, nil)
	if e, ok := s.turnOf(ctx, todo.ID); !ok || e.Judged != nil {
		t.Fatalf("the turn was marked judged without a main reviewer: %+v, %v", e, ok)
	}
	if cur := todoNow(s, todo.ID); cur.DoneAt != nil || cur.Supervision != nil {
		t.Fatalf("the missing main changed the legacy task: %+v", cur)
	}

	setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
	s.applyTaskDone(ctx, todo, work, true, check, nil)
	cur := todoNow(s, todo.ID)
	if cur.DoneAt != nil || cur.Supervision == nil || cur.Supervision.Supervisor != "conv1" || cur.Supervision.State != reviewPending {
		t.Fatalf("the configured main did not receive the legacy review: %+v", cur)
	}
	if e, ok := s.turnOf(ctx, todo.ID); !ok || e.Judged == nil {
		t.Fatalf("the main-supervised retry did not record its judgment: %+v, %v", e, ok)
	}
}

func TestSameRequest(t *testing.T) {
	if !sameRequest("<persona-context kind=\"context\">x</persona-context>\niPad 横屏时登录页崩溃，修好并补测试", "iPad 横屏时登录页崩溃，修好并补测试") ||
		sameRequest("再把「全部 N」挪到最左边", "iPad 横屏时登录页崩溃，修好并补测试") {
		t.Fatal("sameRequest")
	}
}

func captureServiceLogs(s *Service) func() []string {
	var mu sync.Mutex
	var lines []string
	prev := s.logf
	s.logf = func(format string, args ...any) {
		mu.Lock()
		lines = append(lines, fmt.Sprintf(format, args...))
		mu.Unlock()
		if prev != nil {
			prev(format, args...)
		}
	}
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(lines)
	}
}

func TestSuperviseJudgedLogsNonDoneAndError(t *testing.T) {
	longReason := strings.Repeat("r", 220)
	cases := []struct {
		name       string
		check      taskDoneCheck
		err        error
		wantLog    string
		wantSignal string
		wantWait   bool
	}{
		{
			name:       "needs_user",
			check:      taskDoneCheck{Verdict: verdictNeedsUser, Reason: "Owner must approve\n production deploy"},
			wantLog:    "judged needs_user (Owner must approve production deploy)",
			wantSignal: sigIdle,
			wantWait:   true,
		},
		{
			name:       "unsure",
			check:      taskDoneCheck{Verdict: verdictUnsure, Reason: "Insufficient verification evidence"},
			wantLog:    "judged unsure (Insufficient verification evidence)",
			wantSignal: sigUnjudged,
		},
		{
			name:       "not_done",
			check:      taskDoneCheck{Verdict: verdictNotDone, Reason: longReason},
			wantLog:    "judged not_done (" + clip(oneLine(longReason), 200) + ")",
			wantSignal: sigIdle,
		},
		{
			name:       "undelivered",
			check:      taskDoneCheck{Verdict: verdictUndelivered, Reason: "PR still open", Delivery: &TodoDelivery{State: deliveryPR, Gate: "checks"}},
			wantLog:    "judged undelivered (PR still open)",
			wantSignal: sigIdle,
		},
		{
			name:       "waiting",
			check:      taskDoneCheck{Verdict: verdictWaiting, Reason: "Waiting on CI run"},
			wantLog:    "judged waiting (Waiting on CI run)",
			wantSignal: sigIdle,
		},
		{
			name:       "error",
			check:      taskDoneCheck{},
			err:        errors.New("judge upstream timeout\nretry later"),
			wantLog:    "judged error (judge upstream timeout retry later)",
			wantSignal: sigUnjudged,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _, todo := newSupervisedService(t)
			// Hold the digest timer so pending signals stay observable without racing a flush.
			superviseTimed(t, s, superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour})
			logs := captureServiceLogs(s)

			work := time.Now().UTC()
			s.superviseJudged(t.Context(), todo, work, tc.check, tc.err)

			wantLine := fmt.Sprintf("task %s: %s", todo.ID, tc.wantLog)
			gotLogs := logs()
			if !slices.Contains(gotLogs, wantLine) {
				t.Fatalf("logs = %q, want line %q", gotLogs, wantLine)
			}

			cur := todoNow(s, todo.ID)
			if tc.wantWait {
				if cur.Supervision == nil || cur.Supervision.Waits == nil {
					t.Fatalf("needs_user did not record owner wait: %+v", cur.Supervision)
				}
			} else if cur.Supervision != nil && cur.Supervision.State == reviewPending {
				t.Fatalf("non-done judgment entered pending review: %+v", cur.Supervision)
			}

			s.supervise.mu.Lock()
			sig, ok := s.supervise.pending[todo.ID+"|"+tc.wantSignal]
			s.supervise.mu.Unlock()
			if !ok {
				t.Fatalf("expected pending signal %q for %s", tc.wantSignal, tc.name)
			}
			if tc.err != nil && !sig.JudgeDown {
				t.Fatalf("judge error signal missing JudgeDown: %+v", sig)
			}
		})
	}
}

func TestApplyTaskDoneLogsDeferredRecentOwnerInput(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	ctx := t.Context()
	clock := &fakeClock{now: time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)}
	s.taskActivity.now = clock.Now
	s.UserSpoke(ctx, SessionRef{MachineID: "box", SessionID: "s1"})
	until := s.taskInputDeadline(ctx, todo)
	e := takeReportingTurn(t, s, f, todo, "defer-log", 10)
	logs := captureServiceLogs(s)

	s.applyTaskDone(ctx, todo, e.Work, true, taskDoneCheck{Verdict: verdictDone, Reason: "Verified"}, nil)

	wantLine := fmt.Sprintf("task %s: review deferred until %s (recent owner input)", todo.ID, until.UTC().Format(time.RFC3339))
	gotLogs := logs()
	if !slices.Contains(gotLogs, wantLine) {
		t.Fatalf("logs = %q, want line %q", gotLogs, wantLine)
	}
	turn, ok := s.turnOf(ctx, todo.ID)
	if !ok || turn.deferredAction() == nil || !turn.deferredAction().DeferUntil.Equal(until) {
		t.Fatalf("deferred action not saved as expected: ok=%t turn=%+v", ok, turn)
	}
	if got := todoNow(s, todo.ID).Supervision.State; got == reviewPending {
		t.Fatalf("deferred review unexpectedly transitioned to reviewPending")
	}
}

func TestSettleTurnReportingLogsDoneSilentExits(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

	setProgress := func(s *Service, id, kind string) {
		s.todos.mu.Lock()
		td := s.todos.todos[id]
		if td.Supervision == nil {
			td.Supervision = &Supervision{Supervisor: "conv1"}
		}
		if kind == "" {
			td.Supervision.Progress = nil
		} else {
			td.Supervision.Progress = &TaskProgress{Kind: kind, Text: "Reported", At: now}
		}
		s.todos.mu.Unlock()
	}

	t.Run("taskOf miss with empty origin", func(t *testing.T) {
		f := newFakeHub().withMachine()
		s := newTestService(t, f)
		todo := Todo{
			ID:     "todo_no_origin",
			Title:  "Manual task without origin",
			Origin: "",
			Supervision: &Supervision{
				Supervisor: "conv1",
				Progress:   &TaskProgress{Kind: upReportDone, Text: "Finished", At: now},
			},
			Agents: []TodoAgent{{MachineID: "box", SessionID: "s1", Cwd: "/code/app"}},
		}
		putTodo(s, todo)
		logs := captureServiceLogs(s)

		if got := s.settleTurnReporting(context.Background(), "box", "s1", "", nil); got != settleRefused {
			t.Fatalf("settleTurnReporting = %v, want settleRefused", got)
		}
		gotLogs := strings.Join(logs(), "\n")
		if !strings.Contains(gotLogs, todo.ID) || !strings.Contains(gotLogs, "origin empty") {
			t.Fatalf("logs = %q, want task id %q and %q", gotLogs, todo.ID, "origin empty")
		}

		// Control: without upReportDone, stays silent.
		setProgress(s, todo.ID, upReportProgress)
		logs = captureServiceLogs(s)
		if got := s.settleTurnReporting(context.Background(), "box", "s1", "", nil); got != settleRefused {
			t.Fatalf("control settleTurnReporting = %v, want settleRefused", got)
		}
		if got := strings.Join(logs(), "\n"); strings.Contains(got, "origin empty") {
			t.Fatalf("non-done progress should not log origin empty: %q", got)
		}
	})

	t.Run("unreachable node and unsettled agent", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			setup       func(f *fakeHub)
			wantReached string
			wantAgents  string
			wantUnreach bool
		}{
			{
				name: "unreachable",
				setup: func(f *fakeHub) {
					f.mu.Lock()
					f.sessionsFail["box"] = 100
					f.mu.Unlock()
				},
				wantReached: "reached=false",
				wantAgents:  "agents=0",
				wantUnreach: true,
			},
			{
				name: "agent still working",
				setup: func(f *fakeHub) {
					f.setSessions("box", proto.Session{
						MachineID: "box", SessionID: "s1", Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: now,
					})
				},
				wantReached: "reached=true",
				wantAgents:  "agents=1",
				wantUnreach: false,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				reachA, reachB, reachM := agentReachAttempts, agentReachBackoff, agentReachMax
				agentReachAttempts, agentReachBackoff, agentReachMax = 1, time.Millisecond, 50*time.Millisecond
				t.Cleanup(func() { agentReachAttempts, agentReachBackoff, agentReachMax = reachA, reachB, reachM })
				s, f, todo := newSupervisedService(t)
				setProgress(s, todo.ID, upReportDone)
				tc.setup(f)
				logs := captureServiceLogs(s)

				var unreachable bool
				if got := s.settleTurnReporting(t.Context(), "box", "s1", "", &unreachable); got != settleLater {
					t.Fatalf("settleTurnReporting = %v, want settleLater", got)
				}
				if unreachable != tc.wantUnreach {
					t.Fatalf("unreachable = %t, want %t", unreachable, tc.wantUnreach)
				}
				gotLogs := strings.Join(logs(), "\n")
				if !strings.Contains(gotLogs, todo.ID) || !strings.Contains(gotLogs, tc.wantReached) || !strings.Contains(gotLogs, tc.wantAgents) {
					t.Fatalf("logs = %q, want %q, %q, %q", gotLogs, todo.ID, tc.wantReached, tc.wantAgents)
				}

				// Control: without upReportDone, stays silent.
				setProgress(s, todo.ID, upReportProgress)
				logs = captureServiceLogs(s)
				if got := s.settleTurnReporting(t.Context(), "box", "s1", "", &unreachable); got != settleLater {
					t.Fatalf("control settleTurnReporting = %v, want settleLater", got)
				}
				if got := strings.Join(logs(), "\n"); strings.Contains(got, "reached=") {
					t.Fatalf("non-done progress should not log settle deferred: %q", got)
				}
			})
		}
	})

	t.Run("awaiting answer", func(t *testing.T) {
		s, f, todo := newSupervisedService(t)
		setProgress(s, todo.ID, upReportDone)
		f.setSessions("box", proto.Session{
			MachineID: "box", SessionID: "s1", Status: proto.StatusDone, State: proto.StateUnread, Rev: 5, UpdatedAt: now,
		})
		f.setItems(
			proto.Item{ID: "p1", Seq: 1, Kind: proto.KindText, Role: "user", Text: "Finish task", TS: now.Add(-time.Minute)},
			proto.Item{ID: "t1", Seq: 2, Kind: proto.KindToolUse, Role: "assistant", ToolUseID: "call-1", ToolName: "report_to_supervisor", TS: now.Add(-2 * time.Second)},
			proto.Item{ID: "r1", Seq: 3, Kind: proto.KindToolResult, Role: "tool", ToolUseID: "call-1", Text: "ok", TS: now.Add(-time.Second)},
		)
		logs := captureServiceLogs(s)

		if got := s.settleTurnReporting(t.Context(), "box", "s1", "", nil); got != settleLater {
			t.Fatalf("settleTurnReporting = %v, want settleLater", got)
		}
		gotLogs := strings.Join(logs(), "\n")
		if !strings.Contains(gotLogs, todo.ID) || !strings.Contains(gotLogs, "awaiting answer") {
			t.Fatalf("logs = %q, want task id %q and %q", gotLogs, todo.ID, "awaiting answer")
		}
		s.tasks.mu.Lock()
		awaiting := s.tasks.awaitingAnswer[SessionRef{MachineID: "box", SessionID: "s1"}]
		s.tasks.mu.Unlock()
		if !awaiting {
			t.Fatal("awaitingAnswer flag was not recorded")
		}

		// Control: without upReportDone, stays silent.
		setProgress(s, todo.ID, upReportProgress)
		logs = captureServiceLogs(s)
		if got := s.settleTurnReporting(t.Context(), "box", "s1", "", nil); got != settleLater {
			t.Fatalf("control settleTurnReporting = %v, want settleLater", got)
		}
		if got := strings.Join(logs(), "\n"); strings.Contains(got, "awaiting answer") {
			t.Fatalf("non-done progress should not log awaiting answer: %q", got)
		}
	})

	t.Run("unheard non-empty stays silent across all exits", func(t *testing.T) {
		// 1) origin empty with unheard != ""
		f := newFakeHub().withMachine()
		s := newTestService(t, f)
		noOrigin := Todo{
			ID:     "todo_no_origin_watch",
			Title:  "Manual task without origin",
			Origin: "",
			Supervision: &Supervision{
				Supervisor: "conv1",
				Progress:   &TaskProgress{Kind: upReportDone, Text: "Finished", At: now},
			},
			Agents: []TodoAgent{{MachineID: "box", SessionID: "s1", Cwd: "/code/app"}},
		}
		putTodo(s, noOrigin)
		logs := captureServiceLogs(s)
		if got := s.settleTurnReporting(context.Background(), "box", "s1", noOrigin.ID, nil); got != settleRefused {
			t.Fatalf("origin empty with unheard = %v, want settleRefused", got)
		}
		if got := strings.Join(logs(), "\n"); strings.Contains(got, "origin empty") {
			t.Fatalf("watchTurn (unheard!=empty) logged origin empty: %q", got)
		}

		// 2) unsettled agent with unheard != ""
		s2, f2, todo := newSupervisedService(t)
		setProgress(s2, todo.ID, upReportDone)
		f2.setSessions("box", proto.Session{
			MachineID: "box", SessionID: "s1", Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: now,
		})
		logs2 := captureServiceLogs(s2)
		if got := s2.settleTurnReporting(t.Context(), "box", "s1", todo.ID, nil); got != settleLater {
			t.Fatalf("unsettled with unheard = %v, want settleLater", got)
		}
		if got := strings.Join(logs2(), "\n"); strings.Contains(got, "reached=") {
			t.Fatalf("watchTurn (unheard!=empty) logged reached/agents: %q", got)
		}

		// 3) awaiting answer with unheard != "" (closed by userStoppedNotice between tool result and answer)
		f2.setSessions("box", proto.Session{
			MachineID: "box", SessionID: "s1", Status: proto.StatusDone, State: proto.StateUnread, Rev: 6, UpdatedAt: now,
		})
		f2.setItems(
			proto.Item{ID: "p1", Seq: 1, Kind: proto.KindText, Role: "user", Text: "Finish task", TS: now.Add(-time.Minute)},
			proto.Item{ID: "t1", Seq: 2, Kind: proto.KindToolUse, Role: "assistant", ToolUseID: "call-1", ToolName: "report_to_supervisor", TS: now.Add(-2 * time.Second)},
			proto.Item{ID: "r1", Seq: 3, Kind: proto.KindToolResult, Role: "tool", ToolUseID: "call-1", Text: "ok", TS: now.Add(-time.Second)},
			proto.Item{ID: "stop1", Seq: 4, Kind: proto.KindNotice, Role: "system", Text: userStoppedNotice, TS: now},
		)
		logs3 := captureServiceLogs(s2)
		if got := s2.settleTurnReporting(t.Context(), "box", "s1", todo.ID, nil); got != settleHeld {
			t.Fatalf("awaiting answer with unheard = %v, want settleHeld", got)
		}
		if got := strings.Join(logs3(), "\n"); strings.Contains(got, "awaiting answer") {
			t.Fatalf("watchTurn (unheard!=empty) logged awaiting answer: %q", got)
		}
	})
}
