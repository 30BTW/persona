package assistant

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/task/inboxlink"
	"github.com/nwverse/persona/server/internal/assistant/task/links"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/prompts"
)

// New Inbox messages about a supervised task reach its supervisor (#4293; docs/assistant/unified-entry.md
// "Supervision (#3124)" and "Message cards link to tasks"). The AI twin's pass takes new messages from other people into
// an item, and the judge links the item to one of the user's tasks (linkTaskFor). When that task is supervised, its
// supervisor gets the signal inbox through the usual digest: routed to the task's leader conversation or the main one,
// gathered, deduplicated and spaced like any other signal, and several messages about one task before the message goes
// out are one entry, the newest item's, with how many came. A GitHub thread's new messages go straight to the task's
// agent (inboxToAgent, #7346); confirmed delivery to active work needs no supervisor copy (#9916). Off unless
// assistant.inbox_signals is on: each signal is a supervisor turn the user pays for.
//
// Nothing Persona says itself raises one, so a supervisor's turn cannot feed the next: not the reply Persona sent for a
// confirmed suggestion (SentOf), not a bot chat (where Persona's own bot posts its pushes and cards), and not the twin's
// handling chat (what it is told goes into that chat, never into the Inbox). A task waiting for the owner's decision
// hears nothing, as with the other signals, and neither does a task leader's worker: a task leader is a coding agent
// working without permission prompts, and the Inbox's text is other people's.

// sigInbox: new Inbox messages from other people about the task.
const sigInbox = "inbox"

// inboxSignalsOn: assistant.inbox_signals is on (off by default).
func (s *Service) inboxSignalsOn(ctx context.Context) bool {
	v := s.settings(ctx).InboxSignals
	return v != nil && *v
}

func (m inboxModule) remindersEnabled(ctx context.Context) bool {
	return m.s.inboxSignalsOn(ctx)
}

func (m inboxModule) taskReceivesReminder(t Todo, in *prompts.SuperviseInbox) bool {
	if in != nil && !taskapp.InboxLinkAllowsAutomation(context.Background(), m.s.store(), t.ID, in.Item, "") {
		return false
	}
	return m.s.inboxSignalHolds(t) || in.AfterAcceptance && m.s.acceptedFeedbackHolds(t, in) && !m.s.agentSupervised(t)
}

func (m inboxModule) eventUnhandled(ctx context.Context, key string) bool {
	return m.s.taskInboxUnhandled(ctx, key)
}

// superviseInbox raises the inbox signal for those of items (the twin's pass just took new content into them) that are
// linked to a supervised task, while assistant.inbox_signals is on. linked are the items the judge linked in this pass:
// all they hold is new to the supervisor.
//
// An item linked to a task that was closed and carried on by another (continues) follows it there first
// (followContinuations), whatever the switch says: the link and the signal belong to the task doing the work now. A
// message is counted as told only once a signal took it, so one that came while its task could not hear it (closed,
// unsupervised, waiting for the owner) is not lost to the task that can.
func (s *Service) superviseInbox(ctx context.Context, items []*record.InboxItem, linked map[*record.InboxItem]bool) {
	if len(items) == 0 {
		return
	}
	visible := make([]*record.InboxItem, 0, len(items))
	for _, it := range items {
		allowed, err := s.inboxVisibilityModelAllowed(ctx, it)
		if err != nil || !allowed {
			continue
		}
		if todoID := s.inboxLinks().TaskOf(it); todoID != "" && taskapp.InboxLinkAllowsAutomation(ctx, s.store(), todoID, it.ID, "") {
			visible = append(visible, it)
		}
	}
	items = visible
	if len(items) == 0 {
		return
	}
	s.followContinuations(ctx, items)
	if !s.inboxSignalsOn(ctx) {
		return
	}
	todos, news := s.inboxLinks().Look(items, linked)
	for i, it := range items {
		if todos[i] != "" && !taskapp.InboxLinkAllowsAutomation(ctx, s.store(), todos[i], it.ID, "") {
			todos[i] = ""
		}
	}
	type recipient struct {
		task                        Todo
		active, accepted, needsUser bool
	}
	tasks := map[string]recipient{}
	for _, id := range todos {
		if _, seen := tasks[id]; !seen && id != "" {
			t, _ := s.todoNow(id)
			tasks[id] = recipient{
				task:      t,
				active:    s.inboxSignalHolds(t),
				accepted:  taskAcceptedForFeedback(t) && !s.agentSupervised(t),
				needsUser: needsUserWakeEligible(t) && !s.agentSupervised(t),
			}
		}
	}
	foreign, unread := make([]bool, len(items)), make([]bool, len(items))
	for i, g := range news { // the PR roles of the task that can hear an item's new content, read once
		if r, in := tasks[todos[i]], g.Inbox(); in != nil && (r.active || r.accepted || r.needsUser) {
			f, err := s.inboxForeignPRChecked(ctx, r.task, in.Item, in.PRs)
			foreign[i], unread[i] = f, err != nil
		}
	}
	type needsUserInboxWake struct {
		task Todo
		sig  superviseSignal
	}
	var out []superviseSignal
	var needsUserOut []needsUserInboxWake
	afterAcceptance := func(i int, openPR string) bool {
		r := tasks[todos[i]]
		return r.accepted && acceptedPRFeedback(r.task, openPR)
	}
	// Relinked or new meanwhile, or its task cannot hear it (or its PR roles be read): the messages wait, uncounted.
	for i, n := range s.inboxLinks().Take(items, linked, todos, news, s.inboxTodoForwardOn(ctx), func(i int, openPR string) bool {
		r := tasks[todos[i]]
		return !unread[i] && (r.active || r.needsUser || afterAcceptance(i, openPR))
	}) {
		if n.Inbox() == nil || foreign[i] { // another task's PR: counted, not told
			continue
		}
		g, after := inboxSignal(n), afterAcceptance(i, n.OpenPR())
		if r := tasks[todos[i]]; r.needsUser && !after {
			needsUserOut = append(needsUserOut, needsUserInboxWake{task: r.task, sig: g})
			continue
		}
		g.Inbox.AfterAcceptance = after
		out = append(out, g)
	}
	for _, w := range needsUserOut {
		if w.sig.Inbox == nil {
			continue
		}
		s.emitNeedsUserInboxInfo(ctx, w.task, *w.sig.Inbox, "inbox:"+w.sig.Key)
	}
	for _, g := range out {
		allowed, err := s.inboxSignalAllowed(ctx, g.Inbox.Item)
		if err != nil || !allowed {
			continue
		}
		if g.Inbox.AfterAcceptance || !inboxlink.Discussion(g.Inbox.URL) || !s.taskHasAgent(g.Todo) {
			s.signal(g)
			continue
		}
		go s.inboxToAgent(context.WithoutCancel(ctx), g)
	}
}

// inboxToAgent sends what someone else wrote on a task's GitHub thread straight to the task's agent (#7346): a line of
// it and the thread's URL, as someone else's words for the agent to read there itself (sendTaskInput, waiting for an
// agent closed after a stretch of work to resume, up to 5 minutes; its turn ends the task's parking). Confirmed
// delivery to active work stays in the task's routed feed and log, without another supervisor turn. Parked/review/
// owner waits still need the supervisor, as does a failed delivery. The Agent reports scope or authority questions
// through report_to_supervisor; a clipped Inbox preview is not a semantic classifier. In the background: the twin's
// pass does not wait on a node.
func (s *Service) inboxToAgent(ctx context.Context, g superviseSignal) {
	if g.Inbox == nil {
		return
	}
	allowed, err := s.inboxSignalAllowed(ctx, g.Inbox.Item)
	if err != nil || !allowed || !taskapp.InboxLinkAllowsAutomation(ctx, s.store(), g.Todo, g.Inbox.Item, "") {
		return
	}
	in := *g.Inbox
	g.Inbox = &in
	t, ok := s.todoNow(g.Todo)
	if foreign, unread := s.inboxForeignPRChecked(ctx, t, in.Item, s.inboxLinks().PRsNow(in.Item, in.URL, in.PRs...)); unread != nil {
		// Its PR roles unread: neither sent nor told, and uncounted again, so the next pass takes it.
		s.inboxLinks().Untell(in.Item, g.Key, in.Count)
		return
	} else if ok && taskOpen(t) {
		if foreign {
			return
		}
		v := t.Supervision
		active := v != nil && (v.state(t) == "" || v.state(t) == reviewRework) && v.Waits == nil
		e := taskInboxEvent{ID: namedClientID("task inbox\n" + t.ID + "\n" + g.Key), Key: g.Key, Todo: t.ID, Inbox: in}
		e.Prompt = prompts.RenderInboxToAgent(prompts.InboxToAgent{Sender: in.Sender,
			Preview: in.Preview, URL: in.URL, Count: in.Count, Event: e.ID})
		_, err = s.sendTaskInput(ctx, t, e.Prompt, true, &e, false, nil)
		if err != nil {
			_ = s.updateTaskInboxEvents(ctx, func(events map[string]taskInboxEvent) bool {
				if cur, ok := events[e.ID]; ok && !cur.Retried {
					delete(events, e.ID) // the unchanged supervisor fallback owns failed initial delivery
					return true
				}
				return false
			})
			s.logf("task %s: inbox %s not sent to its agent: %v", t.ID, in.Item, err)
		} else {
			in.ToAgent = "sent"
			s.logf("task %s: inbox %s sent to its agent", t.ID, in.Item)
			// Delivery already recorded the routed feed. A wait before or during the send still needs supervision.
			if cur, ok := s.todoNow(t.ID); active && ok && taskOpen(cur) {
				if v := cur.Supervision; v != nil && (v.state(cur) == "" || v.state(cur) == reviewRework) && v.Waits == nil {
					return
				}
			}
		}
	}
	s.signal(g)
}

// taskHasAgent: task id is open and has an agent neither released nor dismissed, one inboxToAgent may reach (without
// asking any node, so a task with none is signaled at once, as before).
func (s *Service) taskHasAgent(id string) bool {
	t, ok := s.todoNow(id)
	return ok && taskOpen(t) && slices.ContainsFunc(t.Agents, func(a TodoAgent) bool { return a.ReleasedAt == nil && a.DismissedAt == nil })
}

func taskAcceptedForFeedback(t Todo) bool {
	return t.DoneAt != nil && !t.Cancelled() && acceptanceStands(t)
}

func acceptedPRFeedback(t Todo, url string) bool {
	return url != "" && taskAcceptedForFeedback(t) && (triageNormalizePRURL(t.PRURL) == url ||
		slices.ContainsFunc(t.PRs, func(u string) bool { return triageNormalizePRURL(u) == url }))
}

func (s *Service) acceptedFeedbackHolds(t Todo, in *prompts.SuperviseInbox) bool {
	url, ok := s.inboxLinks().OpenPROf(in.Item, t.ID)
	if !ok || url != triageNormalizePRURL(in.URL) || !acceptedPRFeedback(t, url) {
		return false
	}
	return taskapp.InboxLinkAllowsAutomation(context.Background(), s.store(), t.ID, in.Item, "")
}

// continuesHops bounds how far a closed task's link follows the tasks that continue it.
const continuesHops = 8

func (s *Service) followContinuations(ctx context.Context, items []*record.InboxItem) {
	var moves []inboxlink.Carried
	now := map[string]string{}
	ts := time.Now().UTC()
	for _, c := range s.inboxLinks().Tasks(items) {
		if !taskapp.InboxLinkAllowsAutomation(ctx, s.store(), c.Task(), c.Item(), "") {
			continue
		}
		cur, seen := now[c.Task()]
		if !seen {
			cur, _ = s.currentTaskOf(c.Task())
			now[c.Task()] = cur
		}
		if cur == "" || cur == c.Task() {
			continue
		}
		src, title, rawURL, prov := c.Ref().Parts()
		_, blocked, _, persistErr := taskapp.PersistGovernedInboxLink(ctx, s.store(), cur, c.Item(), src, title, rawURL, prov,
			links.SourceKindHandoff(), links.AuthorityAutomatic(), links.ConfidenceNone(), ts)
		if persistErr != nil {
			s.logf("inbox: persist continuation link %s -> %s: %v", c.Item(), cur, persistErr)
			continue
		}
		if !blocked {
			moves = append(moves, c.To(cur))
		}
	}
	if len(moves) == 0 {
		return
	}
	moved, writes := s.inboxLinks().Carry(moves)
	for _, c := range moved {
		s.logf("inbox: %s: its task %s was closed and %s carries it on: linked there", c.Item(), c.Task(), c.Now())
	}
	s.inboxLinks().Save(ctx, writes, "its link to the task that carries on its closed one")
}

// currentTaskOf is the task todo id stands for now: itself while it is open; once it is closed (done or cancelled),
// the one open task that continues it, down any line of tasks that continued each other (task_brief_todos.continues).
// "" when there is no such task, or more than one.
func (s *Service) currentTaskOf(id string) (string, bool) {
	if t, ok := s.todoNow(id); !ok {
		return "", false
	} else if taskOpen(t) {
		return id, true
	}
	next := s.tbriefs.ContinuationMap()
	seen := map[string]bool{id: true}
	var open []string
	for hop, line := 0, next[id]; hop < continuesHops && len(line) > 0; hop++ {
		var deeper []string
		for _, c := range line {
			if seen[c] {
				continue
			}
			seen[c] = true
			if t, ok := s.todoNow(c); ok && taskOpen(t) {
				open = append(open, c) // the one doing the work: what continues it is not looked at
			} else if ok {
				deeper = append(deeper, next[c]...)
			}
		}
		line = deeper
	}
	if len(open) != 1 {
		return "", false
	}
	return open[0], true
}

// taskOpen: t is neither done nor cancelled.
func taskOpen(t Todo) bool { return t.DoneAt == nil && !t.Cancelled() }

// inboxSignalHolds: an inbox signal about task t is told its supervisor: t is open and supervised by a conversation, and
// does not wait for the owner's decision.
func (s *Service) inboxSignalHolds(t Todo) bool {
	v := t.Supervision
	return v != nil && t.DoneAt == nil && v.state(t) != reviewNeedsUser && !s.agentSupervised(t)
}

func inboxSignal(n inboxlink.News) superviseSignal {
	return superviseSignal{Todo: n.Todo(), Kind: sigInbox, Key: n.Key(), Inbox: n.Inbox()}
}

// inboxSignalAllowed says whether a model may still be told of the item. One that left the Inbox has no rule to ask: what
// was taken from it while it was here is told.
func (s *Service) inboxSignalAllowed(ctx context.Context, id string) (bool, error) {
	if !s.inbox.sources.Recorded(id) {
		return s.inboxVisibilityModelAllowed(ctx, nil)
	}
	return s.inboxItemModelAllowed(ctx, id)
}

// joinInbox is inbox signal g in the place of cur, which still waits to be told: the newest item, with the messages of
// both.
func joinInbox(cur, g superviseSignal) superviseSignal {
	if cur.Inbox == nil || g.Inbox == nil {
		return g
	}
	in := *g.Inbox
	in.Count += cur.Inbox.Count
	g.Inbox = &in
	return g
}
