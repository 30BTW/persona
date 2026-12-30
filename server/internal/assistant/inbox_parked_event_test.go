//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestInboxParkedEventWakesSupervisorWithoutStartingWorker(t *testing.T) {
	s, f, task := newSupervisedService(t)
	holdDigest(s)
	agent := task.Agents[0]
	f.setSessions(agent.MachineID, proto.Session{MachineID: agent.MachineID, SessionID: agent.SessionID, Status: proto.StatusIdle, State: proto.StateIdle}, proto.Session{MachineID: agent.MachineID, SessionID: "conv1", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle})
	task.Supervision.State = todobook.ReviewParked
	task.Supervision.Reviews = append(task.Supervision.Reviews, TaskReview{At: time.Now().Add(-time.Minute), Verdict: todobook.ReviewParked, WaitingOn: todobook.ParkExternalEvent})
	s.todos.mu.Lock()
	s.todos.todos[task.ID].Supervision = task.Supervision
	s.todos.mu.Unlock()
	it := &record.InboxItem{ID: "notification-42", Source: "connector", Last: "finished", Context: "Release finished; verify the approval before continuing."}
	envelope := formatInboxTodoForwardEnvelope(it, task, "https://release.example.org/tickets/42", todoForwardMatchLink)
	before := len(sentToAgent(f))
	result := s.deliverInboxForwardToTodo(t.Context(), it, task, "https://release.example.org/tickets/42", envelope, nil, false)
	if result.status != TodoForwardFallback || result.sessionID != "conv1" || !result.commitLedger {
		t.Fatalf("notification did not reach supervisor: %+v", result)
	}
	if !hasFallbackDelivery(s, f, "conv1", it.ID) {
		t.Fatal("notification evidence missing from supervisor delivery")
	}
	if len(sentToAgent(f)) != before {
		t.Fatal("parked worker was started before supervisor verification")
	}
	if todoNow(s, task.ID).Supervision.Parking() == nil {
		t.Fatal("notification itself ended parking")
	}
}

func TestMutedInboxOnlyExactWaitWakesSupervisor(t *testing.T) {
	for _, scenario := range []string{"exact", "runtime wait", "different object", "bare id", "old event", "no timestamp", "ordinary registered link", "manual done", "manual read", "visibility excluded", "ambiguous", "background only"} {
		t.Run(scenario, func(t *testing.T) {
			s, f, task := newSupervisedService(t)
			holdDigest(s)
			in := newFakeInbox()
			in.svc = s
			f.mu.Lock()
			f.inbox = in
			f.mu.Unlock()
			if err := s.inboxReady(t.Context()); err != nil {
				t.Fatal(err)
			}
			turnInboxTodoForwardOn(t, s)
			at := time.Now().UTC().Add(-time.Minute)
			object := "https://release.example.org/tickets/42"
			agent := task.Agents[0]
			f.setSessions(agent.MachineID, proto.Session{MachineID: agent.MachineID, SessionID: agent.SessionID, Status: proto.StatusIdle, State: proto.StateIdle}, proto.Session{MachineID: agent.MachineID, SessionID: "conv1", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle})
			task.Supervision.State = todobook.ReviewParked
			task.Supervision.Reviews = append(task.Supervision.Reviews, TaskReview{At: at, Verdict: todobook.ReviewParked, WaitingOn: todobook.ParkExternalEvent, Evidence: &ParkEvidence{Kind: todobook.ParkExternalEvent, URL: object}})
			if scenario == "ordinary registered link" {
				task.Supervision.State, task.Supervision.Reviews = "", nil
				task.PRURL = linkedPRURL
			}
			if scenario == "runtime wait" {
				task.Supervision.State, task.Supervision.Reviews = "", nil
				task.Phase, task.RuntimeAt = assistantwire.TaskPhaseWaiting, at
				task.WaitState = &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal, Target: assistantwire.TaskWaitTarget{Ref: object}}
			}
			s.todos.mu.Lock()
			*s.todos.todos[task.ID] = task
			if scenario == "ambiguous" {
				other := task
				other.ID = "other-waiting-task"
				s.todos.todos[other.ID] = &other
			}
			s.todos.mu.Unlock()
			it := &record.InboxItem{ID: "muted-notification", Source: "connector", Kind: KindBot, Sender: "Release bot", Last: "finished", Preview: "Release update: " + object, UpdatedAt: at.Add(time.Second)}
			switch scenario {
			case "different object":
				it.Preview = object + "0"
			case "bare id":
				it.Preview = "Ticket 42 finished"
			case "old event":
				it.UpdatedAt = at.Add(-time.Second)
			case "no timestamp":
				it.UpdatedAt = time.Time{}
			case "ordinary registered link":
				it.Connector = &InboxConnector{URL: linkedPRURL}
			case "visibility excluded":
				it.VisibilityExcluded = true
			case "background only":
				it.Source, it.Preview = "larkcli", "Unrelated update"
				it.Context = inboxread.LarkCurrentMessages + "[" + it.UpdatedAt.Format(time.RFC3339) + "] Release bot: Unrelated update" + inboxread.LarkBackground + object
			}
			s.inbox.Hold()
			s.inbox.look().Items()[it.ID] = it
			s.inbox.FileMutedLocked(it, at.Add(2*time.Second), "Release bot")
			if scenario == "manual done" {
				it.Done(at.Add(3*time.Second), "user")
			}
			if scenario == "manual read" {
				it.Done(at.Add(3*time.Second), "read")
				s.inbox.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainDone, At: at.Add(3 * time.Second), By: "user"})
			}
			s.inbox.Release()
			before := len(sentToAgent(f))
			s.forwardInboxToTodos(t.Context())
			want := scenario == "exact" || scenario == "runtime wait"
			if want {
				if it.TodoForward == nil || it.TodoForward.Status != TodoForwardFallback || !hasFallbackDelivery(s, f, "conv1", it.ID) {
					t.Fatalf("explicit muted wait did not reach supervisor: %+v", it.TodoForward)
				}
				if it.NowKey() != NowDoneMuted {
					t.Fatal("exception reopened an ordinary muted notification")
				}
				if scenario == "exact" && todoNow(s, task.ID).Supervision.Parking() == nil {
					t.Fatal("notification was treated as completed approval")
				}
				forwardedAt := it.TodoForward.ForwardedAt
				s.forwardInboxToTodos(t.Context())
				if !it.TodoForward.ForwardedAt.Equal(forwardedAt) {
					t.Fatal("repeated sweep redelivered the same muted event")
				}
			} else if it.TodoForward != nil || hasFallbackDelivery(s, f, "conv1", it.ID) {
				t.Fatalf("ordinary or stale muted notification escaped: %+v", it.TodoForward)
			}
			if len(sentToAgent(f)) != before {
				t.Fatal("muted event started a worker before supervisor verification")
			}
		})
	}
}
