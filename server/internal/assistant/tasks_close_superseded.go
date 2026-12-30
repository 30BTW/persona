package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/proto"
)

// Archiving the Agents a later Agent took a task over from (#25467). A continuation (task_plan's continues) or a
// todo_id takeover stops the Agents working on the to-do. A planned continuation keeps their links until its
// replacement takes over. The terminals and released links stay in the task's history. When the task is done, its
// current Agent is stopped and archived as task_retired (tasks_close.go), but doneTaskAgents leaves released links
// out, so the Agent it replaced stayed in the lists until the closed-session pass took it days later, or never while
// a host still held it.
//
// This pass archives such an Agent with the same task_retired source once the task is done, without stopping
// anything: the takeover stopped it already. Only an Agent the same to-do let go of for a later Agent of its own
// counts, and only while no other to-do has linked it since: one moved to another task, removed from this one by
// hand (dismissed), a review's reviewer, or let go with no Agent after it is not this pass's. It must be closed and
// quiet in the sense of the closed-session archive (autoArchivable, with taskCloseIdle for its idle time), started
// by Persona, not archived or restored since the task was done (that was someone's choice), not filed under a
// direction, and without owner activity (sessionActivityReason).

// supersededTaskAgents are the agents of done tasks that a later agent of the same task replaced and that nothing
// has taken since.
func (s *Service) supersededTaskAgents() []doneTaskAgent {
	facts := s.todos.supersededAgents()
	out := make([]doneTaskAgent, 0, len(facts))
	for _, fact := range facts {
		out = append(out, doneTaskAgent{todo: fact.TodoID(), machine: fact.MachineID(), session: fact.SessionID(), doneAt: fact.DoneAt(), superseded: true})
	}
	return out
}

func (b *todoBook) supersededAgents() []todobook.AgentLink {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return todobook.DoneSupersededAgents(b.todos, b.activeBySession)
}

// supersededStillLinked rechecks a after its row was read: its task is still done at the same time and the link
// still counts as superseded.
func (s *Service) supersededStillLinked(a doneTaskAgent) bool {
	return s.todos.supersededLinkCurrent(todobook.NewAgentLink(a.todo, a.machine, a.session, a.doneAt))
}

func (b *todoBook) supersededLinkCurrent(link todobook.AgentLink) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return todobook.SupersededLinkCurrent(b.todos, b.activeBySession, link)
}

// supersededArchivable says whether c, a superseded agent of a task done at doneAt, may be archived now.
func supersededArchivable(c proto.Session, doneAt, now time.Time) bool {
	if !c.StartedByPersona {
		return false
	}
	if at := c.ArchiveChangedAt; at != nil && !at.Before(doneAt) {
		return false // archived or restored since the task was done
	}
	return archiveread.AutoArchivable(c, now, taskCloseIdle, false, false, true, false, doneAt)
}

// archiveSupersededTaskAgents archives the superseded agents of done tasks that may be archived now.
func (s *Service) archiveSupersededTaskAgents(ctx context.Context, now time.Time) {
	if !s.todosLoaded() {
		return
	}
	agents := s.supersededTaskAgents()
	if len(agents) == 0 {
		return
	}
	reachable := map[string]bool{}
	for _, d := range s.devices(ctx) {
		reachable[d.ID] = d.Reachable
	}
	lists := map[string]map[string]proto.Session{}
	var filed map[[2]string]bool
	filedRead := false
	for _, a := range agents {
		if !reachable[a.machine] {
			continue
		}
		c, ok := s.doneTaskAgentRow(ctx, lists, a)
		if !ok || !supersededArchivable(c, a.doneAt, now) {
			continue
		}
		if !filedRead {
			var err error
			if filed, err = s.directionFiledSessions(ctx, s.settings(ctx)); err != nil {
				s.logf("superseded task agents: %v", err)
				return
			}
			filedRead = true
		}
		canonical := s.canonical(a.machine)
		isFiled := false
		for _, id := range append([]string{c.SessionID}, c.Aliases()...) {
			isFiled = isFiled || filed[[2]string{canonical, id}]
		}
		if isFiled || s.sessionActivityReason(ctx, a.machine, a.session, now) != "" || !s.supersededStillLinked(a) {
			continue
		}
		s.logf("task %s: archiving agent %s/%s a later agent took the task over from", a.todo, a.machine, short(a.session))
		s.archiveRetiredTaskAgent(ctx, a, c)
	}
}
