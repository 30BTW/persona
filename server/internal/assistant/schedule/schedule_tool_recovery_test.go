package schedule

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestToolRecoveryOnNextScheduledOccurrence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		c, h := newFallbackHarness(t, false, ctx)
		now := time.Now().UTC()
		task := fallbackTask(now)
		task.StateNote = &TaskStateNote{Revision: 9, Text: "cursor"}
		c.sched.Tasks = []Task{task}
		last, items := priorRunFixture(now.Add(-2 * time.Hour))
		last.SessionID = task.RunSessionID
		last.Due = last.At
		last.Conversation = "resumed"
		last.Phase = assistantwire.ScheduleFailed
		last.QuestionChecks = checkBatch{"todo_ask_pending"}
		last.ToolRecovery.ChecksMissing = true
		first := last
		first.ID = "earlier"
		first.Due = last.Due.Add(-time.Hour)
		first.At = first.Due
		c.sched.Runs = []ScheduleRun{first, last}
		h.base.SetSessions("mac", proto.Session{SessionID: task.RunSessionID, MachineID: "mac", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle})
		next := ScheduleRun{Due: now}
		h.setItems(items...)
		if c.replaceStalledConversation(ctx, task, next) {
			t.Fatal("a later manual turn was displaced")
		}
		h.setItems(items[:3]...)
		if c.replaceStalledConversation(ctx, task, ScheduleRun{Due: now, Manual: true}) || c.replaceStalledConversation(ctx, task, ScheduleRun{Due: now, Retried: true}) {
			t.Fatal("manual run or retry replaced its conversation")
		}
		if !c.replaceStalledConversation(ctx, task, next) {
			t.Fatal("missed two confirmed failures")
		}
		sess, err := c.RunTask(task, now, now, false, false)
		if err != nil {
			t.Fatal(err)
		}
		started, _, _, _ := h.snapshot()
		sends, _ := h.sendRecords()
		got := c.sched.Tasks[0]
		if len(started) != 1 || len(sends) != 0 || sess.SessionID == task.RunSessionID || got.RunSessionID != sess.SessionID || got.StateNote == nil || *got.StateNote != *task.StateNote {
			t.Fatalf("starts=%v sends=%d adopted=%q state=%v", started, len(sends), got.RunSessionID, got.StateNote)
		}
		c.sched.Mu.Lock()
		runs := slices.Clone(c.sched.Runs)
		c.sched.Mu.Unlock()
		if len(runs) != 3 || !runs[2].ToolRecovery.Replaced || runs[0].ID != first.ID || runs[1].ID != last.ID {
			t.Fatalf("recovery replaced history: %+v", runs)
		}
		public, err := json.Marshal(historyResponse(slices.Clone(runs)))
		if err != nil || strings.Contains(string(public), "tool_recovery") {
			t.Fatal("private evidence in public history")
		}
		first.SessionID, last.SessionID = got.RunSessionID, got.RunSessionID
		first.Due, last.Due = now.Add(time.Hour), now.Add(2*time.Hour)
		if stalledToolRun(got, []ScheduleRun{runs[2], first, last}, now.Add(3*time.Hour)) != "" {
			t.Fatal("kept replacing a stalled successor")
		}
		cancel()
		synctest.Wait()
	})
}

func TestStatefulShellOnlyStall(t *testing.T) {
	now := time.Now()
	task := fallbackTask(now)
	task.StateNote = &TaskStateNote{Revision: 8, Text: "cursor"}
	r, items := priorRunFixture(now.Add(-time.Hour))
	r.SessionID = task.RunSessionID
	r.Conversation = "resumed"
	r.StateClaim = runStateClaim{Bound: true, Base: 8}
	r.Phase, r.Status = assistantwire.ScheduleSucceeded, RunOK
	turn := []proto.Item{items[0], {Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash"}, items[1], items[2]}
	if !shellOnlyTurn(r, turn) || shellOnlyTurn(r, turn[1:]) || shellOnlyTurn(r, items[:3]) {
		t.Fatal("wrong shell-only classification")
	}
	for _, other := range []string{"Agent", "mcp__persona__persona_tool_call", "Task"} {
		if shellOnlyTurn(r, append(turn, proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolName: other})) {
			t.Fatalf("counted %s as shell work", other)
		}
	}
	var runs []ScheduleRun
	for i, id := range []string{"a", "b", "c", "d", "e"} {
		r.ID = id
		r.Due = now.Add(time.Duration(i-5) * time.Hour)
		r.At = r.Due
		r.StateClaim = runStateClaim{Bound: true, Base: 8}
		r.ToolRecovery.ShellOnly = i >= 2
		if i < 2 {
			r.StateClaim.Base, r.StateClaim.Saved = uint64(6+i), uint64(7+i)
		}
		runs = append(runs, r)
	}
	if stalledToolRun(task, runs, now) != "e" {
		t.Fatal("did not detect stalled cursor")
	}
	if stalledToolRun(task, runs[:4], now) != "" || stalledToolRun(task, runs[2:], now) != "" {
		t.Fatal("inferred stall without an established pattern")
	}
	later := runs[4]
	later.ID, later.Due, later.At = "f", now, now
	if stalledToolRun(task, append(slices.Clone(runs), later), now.Add(time.Hour)) != later.ID {
		t.Fatal("a delayed verification made the fourth dry turn look like a cursor write")
	}
	for name, change := range map[string]func(*ScheduleRun){
		"quiet":             func(r *ScheduleRun) { r.Quiet = true },
		"saved":             func(r *ScheduleRun) { r.StateClaim.Saved = 9 },
		"unknown":           func(r *ScheduleRun) { r.Phase = assistantwire.ScheduleUnconfirmed },
		"different session": func(r *ScheduleRun) { r.SessionID = "other" },
		"old node":          func(r *ScheduleRun) { r.ToolRecovery = toolRecovery{} },
		"skipped":           func(r *ScheduleRun) { r.Phase = assistantwire.ScheduleSkipped },
	} {
		before := runs[3]
		change(&runs[3])
		if stalledToolRun(task, runs, now) != "" {
			t.Errorf("recovered with %s", name)
		}
		runs[3] = before
	}
}

func TestShellEvidenceAfterReconnect(t *testing.T) {
	for _, path := range []string{"current", "prior"} {
		t.Run(path, func(t *testing.T) {
			c, h, _ := recoveredStateFixture(t, false, true)
			r, items := priorRunFixture(time.Now().UTC().Add(-3 * time.Hour))
			r.Conversation = "resumed"
			r.StateClaim = runStateClaim{Bound: true, Base: 8}
			c.sched.Tasks[0].StateNote = &TaskStateNote{Text: "cursor", Revision: 8}
			c.sched.Runs = []ScheduleRun{r}
			if path == "current" {
				items = items[:3]
			}
			items = slices.Insert(items, 1, proto.Item{ID: "tool", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "tool", TS: items[0].TS}, proto.Item{ID: "result", Role: "user", Kind: proto.KindToolResult, ToolUseID: "tool", TS: items[0].TS})
			for i := range items {
				items[i].Seq = i + 1
			}
			h.setItems(items...)
			c.ReconcileRun(t.Context(), r.MachineID, r.SessionID)
			got := c.sched.Runs[0]
			if got.Phase != assistantwire.ScheduleSucceeded || !got.ToolRecovery.ShellOnly || len(h.sendTimes) != 0 {
				t.Fatalf("phase=%s, evidence=%+v, sends=%d", got.Phase, got.ToolRecovery, len(h.sendTimes))
			}
		})
	}
}
