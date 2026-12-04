//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

var silentOwnerResultFinish = json.RawMessage(`{"visibility":"silent","summary":"Checked the samples."}`)

func ownerDeliveryFinish(at time.Time, visibility string) []proto.Item {
	return []proto.Item{
		{ID: "call", Seq: 2, TS: at, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "finish", ToolName: "mcp__persona__supervision_finish"},
		{ID: "receipt", Seq: 3, TS: at, Role: "user", Kind: proto.KindToolResult, ToolUseID: "finish", Text: `{"visibility":"` + visibility + `"}`},
	}
}

func assertOwnerResultClosed(t *testing.T, s *Service, id string, phase assistantwire.TodoPhase) {
	t.Helper()
	cur := todoNow(s, id)
	review := triageLatestReview(cur.Supervision)
	if cur.DoneAt == nil || cur.DoneBy != db.DoneByReview || review == nil || review.Verdict != reviewAccepted || review.UserCheck {
		t.Fatalf("expected supervisor acceptance without Pass: done=%v, review=%+v", cur.DoneAt, review)
	}
	if a, ok := s.todoAsks(t.Context())[id]; ok {
		t.Fatalf("a finished investigation is still in Needs you: %+v", a)
	}
	projection, err := s.todoViewsOf(t.Context(), map[string]bool{id: true}, time.Now())
	view := projection.byID()[id]
	if needsYou := projection.counts().NeedsYou; err != nil || view.Phase != phase || needsYou != 0 {
		t.Fatalf("expected a finished investigation in phase %s and no attention count: view=%+v, count=%d, err=%v", phase, view, needsYou, err)
	}
}

func assertOwnerResultRefused(t *testing.T, s *Service, id string, err error) {
	t.Helper()
	if !errors.Is(err, errOwnerResultNeedsReview) {
		t.Fatalf("expected owner-result refusal, got %v", err)
	}
	if cur := todoNow(s, id); cur.DoneAt != nil || len(cur.Supervision.Reviews) != 0 {
		t.Fatalf("refusal wrote a review or closed the task: %+v", cur.Supervision)
	}
}

func TestOwnerResultRequiresCurrentVisibleReply(t *testing.T) {
	for _, name := range []string{"visible", "promoted", "stale", "same time", "new Agent turn", "Agent resumed", "silent", "empty promoted",
		"narration", "other conversation", "missing reply ID", "unbound legacy reply", "queued wake", "late duration"} {
		t.Run(name, func(t *testing.T) {
			s, f, todo, at := ownerDeliveryTask(t, nil)
			after := at.Add(time.Nanosecond)
			turn, _ := s.turnOf(t.Context(), todo.ID)
			input := ownerDeliveryInput(after, true)
			input.Source.ConversationID = todo.Origin
			input.Source.TaskResultTurnID = proto.TaskResultTurnID(receiptID(todo.ID, turn))
			items := ownerDeliveryReply(input, after)
			switch name {
			case "promoted", "silent", "empty promoted":
				visibility := "user"
				if name == "silent" {
					visibility = "silent"
				}
				items = ownerDeliveryReply(input, after, ownerDeliveryFinish(at, visibility)...)
				if name == "empty promoted" {
					items[3].Text = "  "
				}
			case "stale":
				items = ownerDeliveryReply(input, at.Add(-time.Second))
			case "same time":
				items = ownerDeliveryReply(input, at)
			case "new Agent turn":
				latest := ownerDeliveryAgentTurn(t, s, f, todo.ID)
				if !latest.After(after) {
					t.Fatal("the second Agent turn must end after the visible reply")
				}
				// A delayed wake can land after the next worker turn, while still naming the previous one.
				input.TS = latest.Add(time.Second)
				items = ownerDeliveryReply(input, input.TS)
			case "Agent resumed":
				// The start arrived before the new runtime row. Its prior, stopped row still looks current.
				s.taskWorking(t.Context(), "box", "s1", startRow{})
			case "narration":
				items[1].Narration = true
			case "other conversation":
				input.Source.ConversationID = "other"
			case "missing reply ID":
				items[1].ID = ""
			case "unbound legacy reply":
				input.Source.TaskResultTurnID = ""
			case "queued wake":
				items[0].Queued = true
			case "late duration":
				items[2].TurnDuration = &proto.TurnDuration{UserItemID: "previous-input"}
			}
			ownerDeliveryHistory(f, todo.Origin, items...)
			_, err := s.runTool(t.Context(), "server", todo.Origin, "task_review", reviewRaw(t, todo.ID, map[string]any{"verdict": reviewAccepted}))
			if name == "visible" || name == "promoted" {
				if err != nil {
					t.Fatalf("visible reply should settle the task: %v", err)
				}
				assertOwnerResultClosed(t, s, todo.ID, assistantwire.TodoPhaseDone)
			} else {
				assertOwnerResultRefused(t, s, todo.ID, err)
			}
		})
	}
}

func TestOwnerResultDoesNotCrossInvestigationsInOneConversation(t *testing.T) {
	s, f, first, _ := ownerDeliveryTask(t, nil)
	second := startOwnerDeliveryTask(t, s, PlanTask{Title: "Check data format", Prompt: "Identify the input file format.", Cwd: "/code/data"})
	afterBoth := ownerDeliveryAgentTurn(t, s, f, second.ID).Add(time.Nanosecond)
	ctx := t.Context()
	var turn taskTurn
	waitFor(t, "review wake for the first investigation", func() bool {
		turn, _ = s.turnOf(ctx, first.ID)
		return turn.Signal != nil && turn.Signal.Kind == sigReview
	})
	g := superviseSignal{Todo: first.ID, Kind: sigReview, Key: turn.Signal.Key, Recipient: turn.Signal.Recipient}
	msg := relayMsg{Tool: superviseTool, Text: "Review the sample comparison.", Signals: encodeDigestSignals([]superviseSignal{g}), At: afterBoth}
	if _, _, err := s.sendRelay(ctx, "server", first.Origin, msg); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	wakes := slices.Clone(f.sentItems[first.Origin])
	f.mu.Unlock()
	if len(wakes) != 1 {
		t.Fatalf("expected one wake in the original conversation, got %d", len(wakes))
	}
	wake := wakes[0]
	if source := prompts.ItemSource(wake); source == nil || source.ConversationID != first.Origin ||
		source.TaskResultTurnID != proto.TaskResultTurnID(receiptID(first.ID, turn)) {
		t.Fatalf("missing task result correlation on the persisted wake: %+v", source)
	}
	ownerDeliveryHistory(f, first.Origin, ownerDeliveryReply(wake, wake.TS.Add(time.Nanosecond))...)

	_, err := s.runTool(ctx, "server", second.Origin, "task_review", reviewRaw(t, second.ID, map[string]any{"verdict": reviewAccepted}))
	assertOwnerResultRefused(t, s, second.ID, err)
	if _, err := s.runTool(ctx, "server", first.Origin, "task_review", reviewRaw(t, first.ID, map[string]any{"verdict": reviewAccepted})); err != nil {
		t.Fatalf("the reply should settle the task named by the wake: %v", err)
	}
	assertOwnerResultClosed(t, s, first.ID, assistantwire.TodoPhaseDone)
}

func TestOwnerResultIgnoresUnrelatedReplyAfterInvestigation(t *testing.T) {
	s, f, todo, at := ownerDeliveryTask(t, nil)
	input := ownerDeliveryInput(at.Add(time.Second), false)
	input.Text = "What is the capital of Portugal?"
	items := ownerDeliveryReply(input, input.TS.Add(time.Second))
	items[1].Text = "Lisbon."
	ownerDeliveryHistory(f, todo.Origin, items...)

	s.reports.mu.Lock()
	if s.reports.pending == nil {
		s.reports.pending = make(map[string]*reportItem)
	}
	s.reports.pending[todo.ID] = &reportItem{todo: todo.ID, state: reportDone}
	s.reports.mu.Unlock()
	_, err := s.runTool(t.Context(), "server", todo.Origin, "task_review", reviewRaw(t, todo.ID, map[string]any{"verdict": reviewAccepted}))
	assertOwnerResultRefused(t, s, todo.ID, err)
	s.reports.mu.Lock()
	_, pending := s.reports.pending[todo.ID]
	s.reports.mu.Unlock()
	if !pending {
		t.Fatal("the unrelated reply withdrew the pending report")
	}
}

func TestOwnerResultDeliveryDuringSupervision(t *testing.T) {
	for _, name := range []string{"visible delivery", "empty", "already silent", "group Inbox", "group with visible reply", "other supervisor"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			s, f, todo, at := ownerDeliveryTask(t, nil)
			self := todo.Origin
			if name == "other supervisor" {
				self = "background"
				setSettings(t, s, func(v *Settings) { v.BackgroundSupervisor = self })
				if err := s.superviseTodo(ctx, todo.ID, self, nil, 0); err != nil {
					t.Fatal(err)
				}
				if !s.backgroundSupervises(ctx, self, todoNow(s, todo.ID)) {
					t.Fatal("the background reviewer lacks review authority")
				}
			}
			if name == "group Inbox" || name == "group with visible reply" {
				id := "connector:example"
				if err := s.inboxReady(ctx); err != nil {
					t.Fatal(err)
				}
				s.inbox.mu.Lock()
				s.inbox.items[id] = &InboxItem{ID: id, Kind: KindMention}
				s.inbox.mu.Unlock()
				if _, err := s.editTodo(ctx, todo.ID, db.TodoEdit{InboxItem: &id}); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.holdPushes(ctx, self); err != nil {
				t.Fatal(err)
			}
			input := ownerDeliveryInput(at.Add(time.Nanosecond), true)
			items := []proto.Item{input}
			if name == "already silent" {
				if _, err := s.toolSupervisionFinish(ctx, self, silentOwnerResultFinish); err != nil {
					t.Fatal(err)
				}
				items = append(items, ownerDeliveryFinish(input.TS, "silent")...)
			}
			if name == "group with visible reply" {
				items = ownerDeliveryReply(input, input.TS.Add(time.Nanosecond))
			}
			ownerDeliveryHistory(f, self, items...)
			fields := map[string]any{"verdict": reviewAccepted, "note": investigationAnswer}
			if name == "empty" {
				fields["note"] = "  "
				fields["delivery_ack"] = "notify_only"
			}
			_, err := s.runTool(ctx, "server", self, "task_review", reviewRaw(t, todo.ID, fields))
			if name != "visible delivery" {
				assertOwnerResultRefused(t, s, todo.ID, err)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			assertOwnerResultClosed(t, s, todo.ID, assistantwire.TodoPhaseDone)
			assertOwnerResultNotice(t, s, todo, at)
			if _, err := s.toolSupervisionFinish(ctx, self, silentOwnerResultFinish); err == nil {
				t.Fatal("a promoted turn accepted a silent finish")
			}
		})
	}
}

func assertOwnerResultNotice(t *testing.T, s *Service, todo Todo, after time.Time) {
	t.Helper()
	items, err := s.feedItems(t.Context(), todo.Origin, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, item := range items {
		if item.Kind == feedNotice && item.Ref == todo.ID && item.At.After(after) && strings.Contains(string(item.Body), investigationAnswer) {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("expected one visible result notice in %s, got %d", todo.Origin, count)
	}
}

func TestOwnerResultVisibleReplyKeepsExplicitHumanGates(t *testing.T) {
	for _, verdict := range []string{reviewUserCheck, reviewNeedsUser} {
		t.Run(verdict, func(t *testing.T) {
			ctx := t.Context()
			s, f, todo, at := ownerDeliveryTask(t, nil)
			ownerDeliveryHistory(f, todo.Origin, ownerDeliveryReply(ownerDeliveryInput(at, false), at.Add(time.Nanosecond))...)
			fields := map[string]any{"verdict": reviewAccepted, "user_check": true, "note": investigationAnswer}
			if verdict == reviewNeedsUser {
				fields = map[string]any{
					"verdict": reviewNeedsUser, "why_owner": "priority", "reason": "Do you want a second comparison?", "recommend": "Keep the result",
					"options":         []DecisionOption{{Label: "Keep the result", LeadsTo: "Finish the comparison"}, {Label: "Compare again", LeadsTo: "Check the next sample"}},
					"cost_of_waiting": "The comparison stays open.",
				}
			}
			if _, err := s.runTool(ctx, "server", todo.Origin, "task_review", reviewRaw(t, todo.ID, fields)); err != nil {
				t.Fatal(err)
			}
			if _, ok := s.todoAsks(ctx)[todo.ID]; !ok {
				t.Fatal("the explicit human gate is missing from Needs you")
			}
			_, err := s.runTool(ctx, "server", todo.Origin, "task_review", reviewRaw(t, todo.ID, map[string]any{"verdict": reviewAccepted}))
			if !errors.Is(err, errOwnerResultNeedsReview) {
				t.Fatalf("the visible reply should not supersede an explicit human gate: %v", err)
			}
			if cur := todoNow(s, todo.ID); cur.DoneAt != nil || cur.Supervision.State != verdict || len(cur.Supervision.Reviews) != 1 {
				t.Fatalf("the explicit human gate changed: done=%v, review=%+v", cur.DoneAt, cur.Supervision)
			}
		})
	}
}

func TestOwnerResultDeliveryPersistsWithReview(t *testing.T) {
	database := todoTestDB(t)
	s, f, todo, at := ownerDeliveryTask(t, database)
	if err := s.holdPushes(t.Context(), todo.Origin); err != nil {
		t.Fatal(err)
	}
	ownerDeliveryHistory(f, todo.Origin, ownerDeliveryInput(at.Add(time.Nanosecond), true))
	if _, err := s.runTool(t.Context(), "server", todo.Origin, "task_review", reviewRaw(t, todo.ID, map[string]any{
		"verdict": reviewAccepted, "reason": investigationAnswer,
	})); err != nil {
		t.Fatal(err)
	}
	// The V2 projection files the unseen delivery under Just finished (phase done) with no Pass or attention count (#21481).
	assertOwnerResultClosed(t, s, todo.ID, assistantwire.TodoPhaseDone)
	if projection, err := s.todoViewsOf(t.Context(), map[string]bool{todo.ID: true}, time.Now()); err != nil {
		t.Fatal(err)
	} else if view := projection.byID()[todo.ID]; view.Section != assistantwire.TodoListSectionJustFinished || view.Reason != assistantwire.TodoReasonClosedUnseen || view.Seen {
		t.Fatalf("expected unseen delivery in just_finished/closed_unseen: view=%+v", view)
	}
	assertOwnerResultNotice(t, s, todo, at)
	if row, err := database.GetTodo(t.Context(), todo.ID); err != nil || row.DoneAt == nil || row.DoneBy != db.DoneByReview {
		t.Fatalf("review closure was not persisted: %+v, %v", row, err)
	}
	// A new manager reads the result and the promotion from storage, before the model writes any final reply.
	restarted, _ := newQuietServiceTimed(t, database, heldSuperviseTimings())
	assertOwnerResultNotice(t, restarted, todo, at)
	restarted.supervise.mu.Lock()
	err := restarted.loadSupervisionHoldsLocked(t.Context())
	held := restarted.supervise.holds[todo.Origin]
	restarted.supervise.mu.Unlock()
	if err != nil || !held.active(time.Now()) || !held.Visible {
		t.Fatalf("expected the active promotion from storage: %+v, %v", held, err)
	}
	if _, err := restarted.toolSupervisionFinish(t.Context(), todo.Origin, silentOwnerResultFinish); err == nil {
		t.Fatal("the persisted promotion was lost across a manager restart")
	}
}

func TestOwnerResultDeliveryRollsBackWhenAgentResumes(t *testing.T) {
	st := &reviewActivityStore{DB: todoTestDB(t)}
	s, f, todo, at := ownerDeliveryTask(t, st)
	if err := s.holdPushes(t.Context(), todo.Origin); err != nil {
		t.Fatal(err)
	}
	ownerDeliveryHistory(f, todo.Origin, ownerDeliveryInput(at.Add(time.Nanosecond), true))
	st.beforeCommit = func() {
		s.tasks.mu.Lock()
		s.tasks.working[todo.ID] = time.Now()
		s.tasks.mu.Unlock()
	}
	_, err := s.runTool(t.Context(), "server", todo.Origin, "task_review", reviewRaw(t, todo.ID, map[string]any{
		"verdict": reviewAccepted, "note": investigationAnswer,
	}))
	assertOwnerResultRefused(t, s, todo.ID, err)
	if row, err := st.GetTodo(t.Context(), todo.ID); err != nil || row.DoneAt != nil {
		t.Fatalf("stale closure escaped rollback: %+v, %v", row, err)
	}
	items, err := s.feedItems(t.Context(), todo.Origin, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.Ref == todo.ID && (item.Kind == feedNotice || item.Kind == feedReview) {
			t.Fatalf("stale delivery escaped rollback: %+v", item)
		}
	}
}
