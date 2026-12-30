package assistant

import (
	"context"
	"fmt"
	"strings"
)

// planInboxSource validates a caller-selected item. matchPlannedInbox handles source inference for plans.
func (s *Service) planInboxSource(ctx context.Context, machine, conversation string, t *PlanTask) error {
	source := strings.TrimSpace(t.InboxItem)
	if source == "none" {
		t.InboxItem, t.InboxHandoff, t.InboxOptOut = "", "", true
		return nil
	}
	t.InboxItem = source
	if t.InboxItem == "" {
		return nil
	}
	if todo, ok := s.todoNow(t.ReuseTodo); ok && todo.InboxItem != "" && todo.InboxItem != t.InboxItem {
		return fmt.Errorf("todo %s already belongs to another Inbox item", todo.ID)
	}
	if err := s.inboxReady(ctx); err != nil {
		return err
	}
	p, err := s.inboxLinks().Named(machine, conversation, inboxPlanOf(*t))
	t.InboxHandoff = p.Handoff()
	return err
}

func (s *Service) checkPlannedInbox(ctx context.Context, conversation string, t PlanTask) error {
	if t.InboxItem == "" {
		return nil
	}
	if todo, ok := s.todoNow(t.ReuseTodo); ok && todo.InboxItem != "" && todo.InboxItem != t.InboxItem {
		return fmt.Errorf("todo %s already belongs to another Inbox item", todo.ID)
	}
	if err := s.inboxReady(ctx); err != nil {
		return err
	}
	return s.inboxLinks().Check(conversation, inboxPlanOf(t))
}

// linkPlannedInbox also says whether a failed save left a newer item write still referring to this task.
