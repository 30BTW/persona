package assistant

import (
	"context"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/task/links"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
)

func (s *Service) planExistingTaskInbox(ctx context.Context, machine, conversation string, source *PlanTask, todo Todo) error {
	if err := s.planInboxSource(ctx, machine, conversation, source); err != nil {
		return err
	}
	if source.InboxItem == "" {
		return nil
	}
	return s.checkExistingTaskInbox(conversation, *source, todo)
}

// A follow-up may belong to an existing task with a different original Inbox
// source. Keep that source and append this item's backlink and Agent chain.
func (s *Service) checkExistingTaskInbox(conversation string, source PlanTask, todo Todo) error {
	if todo.ID != "" && !taskOpen(todo) {
		return fmt.Errorf("task %s is not open; its Inbox item was not linked", todo.ID)
	}
	_, err := s.inboxLinks().Free(conversation, inboxPlanOf(source), todo.ID, false)
	return err
}

// An explicitly selected handoff keeps the backlink on the origin and names an Agent on the receiving task.
func (s *Service) linkExistingTaskInbox(ctx context.Context, conversation string, source PlanTask, todoID, agentTodoID string, agents []SessionRef) error {
	todo, ok := s.todoNow(todoID)
	if !ok {
		return fmt.Errorf("task %s no longer exists", todoID)
	}
	if err := s.checkExistingTaskInbox(conversation, source, todo); err != nil {
		return err
	}
	agentTodo := todo
	if agentTodoID != todoID {
		agentTodo, ok = s.todoNow(agentTodoID)
		if !ok || !taskOpen(agentTodo) {
			return fmt.Errorf("the receiving task %s is no longer open; its Agent was not linked", agentTodoID)
		}
	}
	activeAgents := make([]SessionRef, 0, len(agents))
	for _, ref := range agents {
		for _, a := range agentTodo.Agents {
			if a.MachineID == ref.MachineID && a.SessionID == ref.SessionID && a.ReleasedAt == nil && a.DismissedAt == nil {
				activeAgents = append(activeAgents, ref)
				break
			}
		}
	}
	if len(agents) > 0 && len(activeAgents) == 0 {
		return fmt.Errorf("the Agent no longer works on task %s; its Inbox item was not linked", agentTodoID)
	}
	ref, err := s.inboxLinks().Free(conversation, inboxPlanOf(source), todo.ID, true)
	if err != nil {
		return err
	}
	src, title, rawURL, prov := ref.Parts()
	auth := links.AuthorityExplicit()
	if source.InboxMatch != "" {
		auth = links.AuthorityAutomatic()
	}
	if _, blocked, _, err := taskapp.PersistGovernedInboxLink(ctx, s.store(), todo.ID, source.InboxItem, src, title, rawURL, prov,
		links.SourceKindPlan(), auth, links.ConfidenceNone(), time.Now().UTC()); err != nil {
		return err
	} else if blocked {
		return fmt.Errorf("inbox_item %q was previously rejected from task %s", source.InboxItem, todo.ID)
	}
	w, err := s.inboxLinks().Join(conversation, inboxPlanOf(source), todo.ID, todo.Title, activeAgents)
	if w == nil || err != nil {
		return err
	}
	if s.inboxLinks().Save(ctx, []*ledger.Write{w}, "its existing task and Agent links")[source.InboxItem] {
		return ledger.ErrNotPersisted
	}
	return nil
}
