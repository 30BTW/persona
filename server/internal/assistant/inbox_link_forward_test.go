//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// An exact URL link can be admitted by linkInboxTaskURLs after the forward pass of
// the same handPass already ran (the event arrived before the task/PR binding
// existed). Linking must trigger the idempotent forward pass itself, otherwise the
// event waits for the next collection round (#26188).
func TestLinkInboxTaskURLTriggersForwardAfterAdmission(t *testing.T) {
	ctx := context.Background()
	pr := "https://github.com/example/project/pull/777"
	repoStore := &fakeTodoRepoStore{
		planMemStore: &planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}},
		repos:        map[string][]repository.TaskRepository{},
	}
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, repoStore)
	if _, err := s.updateSettings(ctx, func(v *Settings) error { v.Main = "conv1"; return nil }); err != nil {
		t.Fatal(err)
	}
	s.superviseTimes.gather = time.Millisecond
	in := newFakeInbox()
	f.inbox, in.svc = in, s
	if err := s.inboxReady(ctx); err != nil {
		t.Fatal(err)
	}
	turnInboxTodoForwardOn(t, s)

	todo := agentTask(t, s, f)
	f.setSessions("box", proto.Session{
		SessionID: "sec00001", MachineID: "box", Cwd: "/code/desk", Agent: "claude",
		Title: "PR Agent", Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now(),
	})
	s.todos.mu.Lock()
	s.todos.todos[todo.ID].PRURL = pr
	s.todos.mu.Unlock()

	it := &InboxItem{
		ID: "github:pr777-comment", Source: "github", Kind: KindMention,
		Title: "Review comment on PR #777", Sender: "reviewer", Preview: "Please re-check",
		Last: "c-777", UpdatedAt: time.Now(),
		Connector: &InboxConnector{Thread: "example/project#777", URL: pr + "#discussion_r9"},
	}
	s.inbox.mu.Lock()
	s.inbox.items[it.ID] = it
	s.inbox.mu.Unlock()

	before := len(sentToAgent(f))
	// Run only the exact-link pass, deliberately skipping the forward pass that
	// handPass runs immediately before it.
	s.linkInboxTaskURLs(ctx)

	waitForCondition(t, 5*time.Second, "post-link forward to the agent", func() bool {
		s.inbox.mu.Lock()
		cur := s.inbox.items[it.ID]
		s.inbox.mu.Unlock()
		return cur != nil && cur.TodoForward != nil && isTerminalTodoForwardStatus(cur.TodoForward.Status)
	})
	if got := len(sentToAgent(f)) - before; got < 1 {
		t.Fatalf("link admission did not trigger a forward: sent=%d", got)
	}

	// The same pass must stay idempotent: a synchronous re-run of the forward pass
	// (the triggered goroutine has reached the terminal status above) sends nothing new.
	s.forwardInboxToTodos(ctx)
	if got := len(sentToAgent(f)) - before; got > 1 {
		t.Fatalf("duplicate forward pass sent again: total new sends=%d, want 1", got)
	}
}

// A manual SyncInboxTaskLink to an open task likewise kicks the forward pass when
// the inbox todo-forward switch is on, even if the in-memory pointer needs no edit.
func TestSyncInboxTaskLinkTriggersForward(t *testing.T) {
	ctx := context.Background()
	repoStore := &fakeTodoRepoStore{
		planMemStore: &planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}},
		repos:        map[string][]repository.TaskRepository{},
	}
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, repoStore)
	if _, err := s.updateSettings(ctx, func(v *Settings) error { v.Main = "conv1"; return nil }); err != nil {
		t.Fatal(err)
	}
	s.superviseTimes.gather = time.Millisecond
	in := newFakeInbox()
	f.inbox, in.svc = in, s
	if err := s.inboxReady(ctx); err != nil {
		t.Fatal(err)
	}
	turnInboxTodoForwardOn(t, s)

	todo := agentTask(t, s, f)
	f.setSessions("box", proto.Session{
		SessionID: "sec00001", MachineID: "box", Cwd: "/code/desk", Agent: "claude",
		Title: "PR Agent", Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now(),
	})
	s.todos.mu.Lock()
	s.todos.todos[todo.ID].PRURL = "https://github.com/example/project/pull/888"
	s.todos.mu.Unlock()

	it := &InboxItem{
		ID: "github:pr888-comment", Source: "github", Kind: KindMention,
		Title: "Review on PR #888", Sender: "reviewer", Last: "c-888", UpdatedAt: time.Now(),
		Connector: &InboxConnector{Thread: "example/project#888", URL: "https://github.com/example/project/pull/888#discussion_r1"},
	}
	s.inbox.mu.Lock()
	s.inbox.items[it.ID] = it
	s.inbox.mu.Unlock()

	before := len(sentToAgent(f))
	s.SyncInboxTaskLink(ctx, assistantwire.ExternalInboxItemID(it.ID), "", assistantwire.TaskID(todo.ID))

	waitForCondition(t, 5*time.Second, "manual link forward", func() bool {
		s.inbox.mu.Lock()
		cur := s.inbox.items[it.ID]
		s.inbox.mu.Unlock()
		return cur != nil && cur.TodoForward != nil && isTerminalTodoForwardStatus(cur.TodoForward.Status)
	})
	if got := len(sentToAgent(f)) - before; got < 1 {
		t.Fatalf("manual link did not trigger a forward: sent=%d", got)
	}
}
