package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// sendFailsOnceHub refuses the first message handed to a node, as a node does while a dialog is open in the tab.
type sendFailsOnceHub struct {
	*resumeFakeHub
	refused atomic.Bool
}

func (h *sendFailsOnceHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == assistantwire.DeviceSessionSend && h.refused.CompareAndSwap(false, true) {
		return nil, errors.New("dialog_open")
	}
	return h.resumeFakeHub.DeviceCall(ctx, p)
}

// deleteFailsOnceStore fails the first to-do deletion, as a passing database error does.
type deleteFailsOnceStore struct {
	*db.DB
	failed atomic.Bool
}

func (s *deleteFailsOnceStore) DeleteTodo(ctx context.Context, id string) error {
	if s.failed.CompareAndSwap(false, true) {
		return errors.New("synthetic delete failure")
	}
	return s.DB.DeleteTodo(ctx, id)
}

// agent_send makes a task for its message and puts the Agent on it before it sends. When the send fails and that task
// cannot be taken back either, the task is closed as a failed start instead. The message never reached the Agent, so
// no round ran on the task, and it must not keep the Agent either in memory or after a hub restart: the next message
// with a task goes out on a new task.
func TestAgentSendTaskThatCannotBeTakenBackLeavesTheAgentFree(t *testing.T) {
	for _, reload := range []bool{false, true} {
		name := "same process"
		if reload {
			name = "after reload"
		}
		t.Run(name, func(t *testing.T) {
			pg := openIsolatedManagerDB(t)
			if err := pg.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "conv1"}); err != nil {
				t.Fatal(err)
			}
			st := &deleteFailsOnceStore{DB: pg}
			hub := &sendFailsOnceHub{resumeFakeHub: newResumeFakeHub()}
			hub.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/u/.persona/assistant"})
			hub.setSessions("box", proto.Session{SessionID: "wrk00001", MachineID: "box", Agent: "claude", Status: proto.StatusIdle, PaneID: "%1", Cwd: "/code/app"})
			svc := newService(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: func(string, ...any) {}})
			t.Cleanup(func() { svc.Close() })

			args := map[string]any{"machine": "box", "session_id": "wrk00001", "text": "Fix the login handler",
				"task": map[string]any{"title": "Fix login", "done_when": []string{"tests pass"}}}
			_, err := runToolJSON(t, svc, "conv1", "agent_send", args)
			first := regexp.MustCompile(`task (todo_\w+) was closed again`).FindStringSubmatch(fmt.Sprint(err))
			if first == nil || !strings.Contains(err.Error(), "dialog_open") {
				t.Fatalf("a failed send whose task could not be taken back: %v", err)
			}

			links, err := pg.ListAllTodoAgents(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if len(links) != 1 || links[0].TodoID != first[1] || links[0].ReleasedAt == nil || links[0].DismissedAt == nil || links[0].StartError == "" {
				t.Fatalf("failed adoption link did not persist no-round release/dismissal/start_error: %+v", links)
			}

			if reload {
				svc.Close()
				svc = newService(assistant.Options{Hub: hub, Store: func() assistant.Store { return pg }, Logf: func(string, ...any) {}})
			}

			res, err := runToolJSON(t, svc, "conv1", "agent_send", args)
			if err != nil || strings.Contains(res, first[1]) || !strings.Contains(res, "It is now your task") {
				t.Fatalf("the next send with a task stayed on the closed task %s: %q, %v", first[1], res, err)
			}
		})
	}
}
