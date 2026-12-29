package assistant

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/inboxlink"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Matching owns no source actions: it only proposes a reversible task link from this manager's snapshot.
func (s *Service) matchPlannedInbox(ctx context.Context, machine, conversation string, t *PlanTask) error {
	if t.InboxOptOut {
		return nil
	}
	if t.InboxItem != "" || t.Continues != "" {
		return nil
	}
	if err := s.inboxReady(ctx); err != nil {
		return nil
	}
	cfg, err := s.inboxConfigFresh(ctx)
	if err != nil {
		return nil
	}
	if t.Brief != nil && t.Brief.Request != nil {
		t.InboxMatchText = t.Brief.Request.Text
	}
	if todo, ok := s.todoNow(t.ReuseTodo); ok && todo.InboxItem != "" {
		return nil
	}
	p, err := s.inboxLinks().Infer(machine, conversation, inboxPlanOf(*t), cfg.Visibility, time.Now())
	t.InboxItem, t.InboxHandoff, t.InboxMatch, t.InboxCandidates = p.Item(), p.Handoff(), p.Version(), p.Candidates()
	return err
}

// inboxPlanOf is what task t says of the item it is for.
func inboxPlanOf(t PlanTask) inboxlink.Plan {
	return inboxlink.NewPlan(t.InboxItem, t.InboxHandoff, t.InboxMatch, t.InboxCandidates, t.Title+"\n"+t.Prompt+"\n"+t.InboxMatchText, t.ReuseTodo, t.ReservedTodoID, t.TodoID)
}

// A delayed Start never silently converts a stale soft match into an explicit source or another topic.
func (s *Service) refreshSoftInbox(ctx context.Context, t *PlanTask) {
	if t.InboxMatch == "" {
		return
	}
	cfg, err := s.inboxConfigFresh(ctx)
	if err == nil {
		err = s.inboxLinks().Refresh(inboxPlanOf(*t), cfg.Visibility)
	}
	if err != nil {
		t.InboxItem, t.InboxMatch, t.InboxMatchText = "", "", ""
		t.InboxNotice = "automatic_link_removed"
	}
}

// Notes use the existing tool result; no new client view or source action is needed.
func (s *Service) inboxPlanNotes(ctx context.Context, tasks []PlanTask) string {
	var out strings.Builder
	for _, task := range tasks {
		if task.InboxNotice != "" {
			out.WriteString("\n" + i18n.T(s.lang(ctx), "assistant-tasks.inbox_link_removed"))
		}
		if task.InboxItem == "" && len(task.InboxCandidates) > 0 {
			out.WriteString("\n" + i18n.T(s.lang(ctx), "assistant-tasks.inbox_candidates", i18n.Args{"items": strings.Join(task.InboxCandidates, ", ")}))
		}
	}
	return out.String()
}
