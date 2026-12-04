//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Two findings the unified dispatch and supervision design's later stages build on, pinned as they are today so the
// stage that changes them changes these tests with them.

// todo_list conversation_id=self filters by a to-do's ConversationID, the optional conversation the owner tied it to
// (#21058), not by the conversation that started it: a task a conversation planned names that conversation as its
// origin and supervisor and leaves ConversationID empty, so the planner does not find it under "self". The fix reads
// custody (who answers for the task's agents), not a second field.
func TestTodoListSelfMissesATaskTheConversationStarted(t *testing.T) {
	s := newStorelessService(t, newFakeHub().withMachine())
	ctx := context.Background()
	if err := s.ensureTodosLoaded(ctx); err != nil {
		t.Fatal(err)
	}
	s.todos.mu.Lock()
	s.todos.todos["todo_planned"] = &Todo{ID: "todo_planned", Title: "Planned by the space conversation",
		Origin: "space-conv", Supervision: &Supervision{Supervisor: "space-conv"}}
	s.todos.todos["todo_tied"] = &Todo{ID: "todo_tied", Title: "Tied to the space conversation", ConversationID: "space-conv"}
	s.todos.mu.Unlock()
	args, err := json.Marshal(map[string]string{"conversation_id": "self"})
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.toolTodoListFor(ctx, "space-conv", args)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Tied to the space conversation") {
		t.Errorf("the to-do tied to the conversation is missing:\n%s", out)
	}
	if strings.Contains(out, "Planned by the space conversation") {
		t.Errorf("the planned task is listed under self: the finding no longer holds, update the design's section 8:\n%s", out)
	}
}

// A report delivered to an assistant conversation waits while the owner's turn there runs: the gate armed when the
// owner speaks holds until a session list shows the round over, and a round a list keeps showing working holds it up
// to ownerTurnMax (30 minutes). A child's progress therefore reaches its dispatching conversation only between the
// owner's turns, which is what the in-turn delivery of a later stage replaces.
func TestOwnerTurnGateHoldsReportsUntilTheRoundEnds(t *testing.T) {
	s := newStorelessService(t, newFakeHub().withMachine())
	start := time.Now().UTC()
	working := []proto.Session{{SessionID: "conv", MachineID: "server", Assistant: true, Status: proto.StatusWorking}}
	done := []proto.Session{{SessionID: "conv", MachineID: "server", Assistant: true, Status: proto.StatusDone}}

	s.relays.mu.Lock()
	s.relays.ownerSpokeLocked("conv", start)
	s.relays.ownerRoundsSeenLocked(working, start.Add(time.Second))
	s.relays.mu.Unlock()
	if !s.a2aOwnerTurnActive("conv", start.Add(20*time.Minute)) {
		t.Error("a round still working twenty minutes on does not hold a report")
	}
	if s.a2aOwnerTurnActive("conv", start.Add(ownerTurnMax+time.Second)) {
		t.Error("the gate outlived its hard cap")
	}

	s.relays.mu.Lock()
	s.relays.ownerSpokeLocked("conv", start)
	s.relays.ownerRoundsSeenLocked(working, start.Add(time.Second))
	s.relays.ownerRoundsSeenLocked(done, start.Add(2*time.Second))
	s.relays.mu.Unlock()
	if s.a2aOwnerTurnActive("conv", start.Add(3*time.Second)) {
		t.Error("the gate held after the round was seen over")
	}
	if s.a2aOwnerTurnActive("other", start) {
		t.Error("a conversation the owner did not speak in is held")
	}
}
