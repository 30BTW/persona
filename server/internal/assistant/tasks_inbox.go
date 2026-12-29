package assistant

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/task/links"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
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
func (s *Service) linkPlannedInbox(ctx context.Context, conversation string, t PlanTask, todo Todo) (keep bool, err error) {
	if t.InboxItem == "" {
		return false, nil
	}
	if todo.InboxItem != "" && todo.InboxItem != t.InboxItem {
		return false, fmt.Errorf("todo %s already belongs to another Inbox item", todo.ID)
	}
	ref, err := s.inboxLinks().Checked(conversation, inboxPlanOf(t))
	if err != nil {
		return false, err
	}
	src, title, rawURL, prov := ref.Parts()
	auth := links.AuthorityExplicit()
	if t.InboxMatch != "" {
		auth = links.AuthorityAutomatic()
	}
	if _, blocked, _, pErr := taskapp.PersistGovernedInboxLink(ctx, s.store(), todo.ID, t.InboxItem, src, title, rawURL, prov,
		links.SourceKindPlan(), auth, links.ConfidenceNone(), time.Now().UTC()); pErr != nil {
		return false, pErr
	} else if blocked {
		return false, fmt.Errorf("inbox_item %q was previously rejected from task %s", t.InboxItem, todo.ID)
	}
	changed := todo.InboxItem != t.InboxItem
	if changed {
		if _, err := s.editTodo(ctx, todo.ID, db.TodoEdit{InboxItem: &t.InboxItem}); err != nil {
			return false, err
		}
	}
	writes, err := s.inboxLinks().Link(conversation, inboxPlanOf(t), todo.ID)
	if err == nil {
		for _, bad := range s.inboxLinks().Save(ctx, writes, "its planned task link") {
			if bad {
				err = ledger.ErrNotPersisted
			}
		}
		if err != nil && s.inboxLinks().Holds(t.InboxItem, todo.ID) {
			return true, err
		}
	}
	if err != nil && changed {
		if _, undoErr := s.editTodo(ctx, todo.ID, db.TodoEdit{InboxItem: &todo.InboxItem}); undoErr != nil {
			return false, fmt.Errorf("%w (restoring the task source also failed: %v)", err, undoErr)
		}
	}
	return false, err
}
