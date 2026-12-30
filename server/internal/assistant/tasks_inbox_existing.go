package assistant

import (
	"context"
	"fmt"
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
