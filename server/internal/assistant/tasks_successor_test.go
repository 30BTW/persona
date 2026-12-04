//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTaskRelaySkipsIneligibleSessions(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	now := time.Now()
	machine := todo.Agents[0].MachineID
	worker := proto.Session{MachineID: machine, SessionID: todo.Agents[0].SessionID,
		Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: now}
	child := proto.Session{MachineID: machine, SessionID: "child", IsSubagent: true,
		Status: proto.StatusDone, State: proto.StateUnread, UpdatedAt: now}
	history := proto.Session{MachineID: machine, SessionID: "history", SourceKind: "codex_history",
		Status: proto.StatusDone, State: proto.StateUnread, UpdatedAt: now.Add(time.Second),
		Capabilities: &proto.SessionCapabilities{Read: true}}
	for _, c := range []proto.Session{child, history} {
		if err := s.linkTodoAgent(t.Context(), todo.ID, machine, c.SessionID, "", "", ""); err != nil {
			t.Fatal(err)
		}
	}
	f.setSessions(machine, child, history, worker)
	item, err := s.relayToTask(t.Context(), todo.Origin, todo.ID, "Use the alternative.", "Use the alternative.", nil)
	var body struct {
		SessionID string `json:"session_id"`
	}
	if err != nil || json.Unmarshal(item.Body, &body) != nil || body.SessionID != worker.SessionID {
		t.Fatalf("relay did not reach the live worker: %s, %v", item.Body, err)
	}

	f.setSessions(machine, child, history)
	before := len(sentToAgent(f))
	if _, err := s.relayToTask(t.Context(), todo.Origin, todo.ID, "Use the alternative.", "Use the alternative.", nil); !noAgentCanTake(err) {
		t.Fatalf("expected the no-Agent supervisor fallback, got %v", err)
	}
	if len(sentToAgent(f)) != before {
		t.Fatal("relay sent a message to an ineligible session")
	}
}

func TestTaskRelayRetriesOtherMachineAfterFiltering(t *testing.T) {
	for _, tc := range []struct {
		name           string
		stoppedPrimary bool
		recovers       bool
		checked        bool
		successor      bool
	}{
		{name: "finished subagent and recovered worker", recovers: true},
		{name: "finished subagent and unreachable worker"},
		{name: "stopped primary and recovered worker", stoppedPrimary: true, recovers: true},
		{name: "stopped primary and unreachable worker", stoppedPrimary: true},
		{name: "checked route reaches recovered worker", stoppedPrimary: true, recovers: true, checked: true},
		{name: "checked route starts successor when machines are reachable and no worker remains", stoppedPrimary: true, checked: true, successor: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := newQuietService(t)
			ineligible := proto.Session{MachineID: "machine-a", SessionID: "previous-worker", IsSubagent: true,
				Status: proto.StatusDone, State: proto.StateUnread}
			if tc.stoppedPrimary {
				ineligible.IsSubagent, ineligible.Status, ineligible.State = false, proto.StatusOffline, proto.StateOffline
				ineligible.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true}
			}
			worker := proto.Session{MachineID: "machine-b", SessionID: "worker", Status: proto.StatusIdle, State: proto.StateIdle}
			todo := Todo{ID: "todo_relay", Origin: "conv1", Agents: []TodoAgent{
				{MachineID: ineligible.MachineID, SessionID: ineligible.SessionID},
				{MachineID: worker.MachineID, SessionID: worker.SessionID},
			}}
			putTodo(s, todo)
			f.setSessions(ineligible.MachineID, ineligible)
			if tc.successor {
				f.setSessions(worker.MachineID)
			} else {
				f.setSessions(worker.MachineID, worker)
			}
			failures := 1
			if !tc.recovers && !tc.successor {
				failures += agentReachAttempts
			}
			f.mu.Lock()
			f.sessionsFail[worker.MachineID] = failures
			firstMachineLists := 0
			if tc.successor {
				f.onList = func(h *fakeHub, machine string) {
					if machine == ineligible.MachineID {
						firstMachineLists++
						if firstMachineLists == 2 {
							h.sessions[machine] = nil
						}
					}
				}
			}
			f.mu.Unlock()

			const decision = "Use the alternative."
			route := func(ctx context.Context, conversation, todoID, text string, guard func(Todo) bool) (FeedItem, error) {
				return s.relayToTask(ctx, conversation, todoID, text, decision, guard)
			}
			var guard func(Todo) bool
			if tc.checked {
				route, guard = s.routeToTaskChecked, func(cur Todo) bool { return cur.ID == todo.ID }
			}
			item, err := route(t.Context(), todo.Origin, todo.ID, decision, guard)
			if tc.successor {
				f.mu.Lock()
				listedAgain := firstMachineLists >= 2
				f.mu.Unlock()
				if !listedAgain {
					t.Fatal("checked route started a successor before rechecking the stopped worker")
				}
				var body struct {
					NewAgent   string `json:"new_agent"`
					NewMachine string `json:"new_agent_machine"`
				}
				if err != nil || json.Unmarshal(item.Body, &body) != nil || body.NewAgent == "" || body.NewMachine != ineligible.MachineID {
					t.Fatalf("checked route did not start the stopped agent's successor: %s, %v", item.Body, err)
				}
				return
			}
			if !tc.recovers {
				var routeErr *i18n.Message
				if !errors.As(err, &routeErr) || routeErr.Key != "assistant-tasks.route_offline" || noAgentCanTake(err) {
					t.Fatalf("expected a retryable offline error, got %v", err)
				}
				if len(sentToAgent(f)) != 0 {
					t.Fatal("relay sent a message while the worker was unreachable")
				}
				return
			}
			var body struct {
				MachineID string `json:"machine_id"`
				SessionID string `json:"session_id"`
			}
			if err != nil || json.Unmarshal(item.Body, &body) != nil || body.MachineID != worker.MachineID || body.SessionID != worker.SessionID {
				t.Fatalf("relay did not reach the recovered worker: %s, %v", item.Body, err)
			}
			if sent := sentToAgent(f); len(sent) != 1 || sent[0] != decision {
				t.Fatalf("expected one decision message, got %v", sent)
			}
		})
	}
}

// A task whose agents have all stopped (read-only, #4754): the user's message on its card starts a new agent for it,
// on the same computer, in the same directory with the same launcher, its first message the user's after who worked
// on it before and that agent's last reply; the new agent is linked to the task and the feed line names it. Persona's
// own follow-ups (a rework, a relayed answer) start nothing and send nothing.
func TestStoppedTaskGoesOnWithANewAgent(t *testing.T) {
	s, f := newQuietService(t)
	secretary(f)
	ctx := context.Background()
	if _, err := runJSON(t, s, "conv1", "agent_send", map[string]any{"machine": "box", "session_id": "sec00001", "text": "把周报数据拉一下",
		"task": map[string]any{"title": "拉周报数据"}}); err != nil {
		t.Fatal(err)
	}
	todo := onlyTodo(s)
	// Its agent stops: the node lists it read-only.
	f.setSessions("box", proto.Session{SessionID: "sec00001", MachineID: "box", Cwd: "/code/desk", Agent: "claude", Title: "秘书",
		Launcher: "work", PermissionMode: "acceptEdits", LastText: "表格在 /code/desk/out.xlsx",
		Status: proto.StatusOffline, State: proto.StateOffline, UpdatedAt: time.Now(),
		Capabilities: &proto.SessionCapabilities{Read: true, Terminal: true}, ReadOnlyReason: "stopped"})
	sent := len(sentToAgent(f))

	if _, err := s.sendToTask(ctx, todo, "（督办：返工）"); !errors.Is(err, errTaskAgentsStopped) {
		t.Fatalf("rework to a stopped task: %v", err)
	}
	if _, err := s.routeToTaskAs(ctx, "conv1", todo.ID, "接着把环比也算上", "acceptance", "接着把环比也算上", nil); err == nil {
		t.Fatal("a relayed answer went to a stopped task")
	}
	f.mu.Lock()
	starts := len(f.starts)
	f.mu.Unlock()
	if starts != 0 || len(sentToAgent(f)) != sent {
		t.Fatalf("Persona's follow-ups started %d agents, sent %d", starts, len(sentToAgent(f))-sent)
	}

	item, err := s.routeToTask(ctx, "conv1", todo.ID, "接着把环比也算上")
	if err != nil {
		t.Fatalf("the user's message: %v", err)
	}
	f.mu.Lock()
	if len(f.starts) != 1 {
		f.mu.Unlock()
		t.Fatalf("started %d agents", len(f.starts))
	}
	start := f.starts[0]
	f.mu.Unlock()
	prompt, _ := start["prompt"].(string)
	if start["cwd"] != "/code/desk" || start["launcher"] != "work" || start["permission_mode"] != "acceptEdits" ||
		!strings.Contains(prompt, "秘书") || !strings.Contains(prompt, "sec00001") ||
		!strings.Contains(prompt, "/code/desk/out.xlsx") || !strings.HasSuffix(prompt, "接着把环比也算上") {
		t.Fatalf("start = %v", start)
	}
	var body struct {
		NewAgent string `json:"new_agent"`
	}
	_ = json.Unmarshal(item.Body, &body)
	if body.NewAgent == "" {
		t.Fatalf("the feed line does not name the new agent: %s", item.Body)
	}
	linked := false
	for _, a := range todoNow(s, todo.ID).Agents {
		linked = linked || a.SessionID == body.NewAgent
	}
	if !linked {
		t.Fatalf("the new agent %s is not on the task: %+v", body.NewAgent, todoNow(s, todo.ID).Agents)
	}
	if len(sentToAgent(f)) != sent {
		t.Fatal("the stopped agent was sent the message")
	}
}
