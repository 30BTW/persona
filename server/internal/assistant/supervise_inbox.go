package assistant

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/inboxlink"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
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
	return m.s.tasks.turns.InboxUnhandled(ctx, key)
}

// superviseInbox raises the inbox signal for those of items (the twin's pass just took new content into them) that are
// linked to a supervised task, while assistant.inbox_signals is on. linked are the items the judge linked in this pass:
// all they hold is new to the supervisor.
//
// An item linked to a task that was closed and carried on by another (continues) follows it there first
// (followContinuations), whatever the switch says: the link and the signal belong to the task doing the work now. A
// message is counted as told only once a signal took it, so one that came while its task could not hear it (closed,
// unsupervised, waiting for the owner) is not lost to the task that can.
func (s *Service) superviseInbox(ctx context.Context, items []ledger.Ref, linked map[ledger.Ref]bool) {
	if len(items) == 0 {
		return
	}
	visible := make([]ledger.Ref, 0, len(items))
	for _, r := range items {
		allowed, err := s.inboxRefModelAllowed(ctx, r)
		if err != nil || !allowed {
			continue
		}
		if todoID := s.inboxLinks().TaskOf(r); todoID != "" && taskapp.InboxLinkAllowsAutomation(ctx, s.store(), todoID, r.ID(), "") {
			visible = append(visible, r)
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
	for i, r := range items {
		if todos[i] != "" && !taskapp.InboxLinkAllowsAutomation(ctx, s.store(), todos[i], r.ID(), "") {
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
	foreign, unread, hidden := make([]bool, len(items)), make([]bool, len(items)), make([]bool, len(items))
	for i, g := range news { // the PR roles and visibility of the task that can hear an item's new content, read once
		r, in := tasks[todos[i]], g.Inbox()
		if in != nil && (r.active || r.needsUser) && s.ciToldElsewhere(ctx, r.task, items[i]) {
			unread[i] = true // uncounted, it is news again once the PR status no longer tells of it
		} else if in != nil && (r.active || r.accepted || r.needsUser) {
			f, err := s.inboxForeignPRChecked(ctx, r.task, in.Item, in.PRs)
			foreign[i], unread[i] = f, err != nil
			allowed, visErr := s.inboxSignalAllowed(ctx, in.Item)
			switch {
			case visErr != nil:
				unread[i] = true // read again next pass; Take does not count it
			case !allowed:
				hidden[i] = true // counted by Take, but not told after
			}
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
		if n.Inbox() == nil || foreign[i] || hidden[i] { // another task's PR, or hidden after queued: counted, not told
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
	// The send re-reads visibility after the pre-Take check; a failure between the two reads is rare and queues the
	// supervisor signal, whose digest rechecks again before rendering.
	allowed, err := s.inboxSignalAllowed(ctx, g.Inbox.Item)
	if err != nil {
		s.signal(g)
		return
	}
	if !allowed || !taskapp.InboxLinkAllowsAutomation(ctx, s.store(), g.Todo, g.Inbox.Item, "") {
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
		active := v != nil && (v.StateOf(t) == "" || v.StateOf(t) == todobook.ReviewRework) && v.Waits == nil
		e := turns.TaskInboxEvent{ID: namedClientID("task inbox\n" + t.ID + "\n" + g.Key), Key: g.Key, Todo: t.ID, Inbox: in}
		e.Prompt = prompts.RenderInboxToAgent(prompts.InboxToAgent{Sender: in.Sender,
			Preview: in.Preview, URL: in.URL, Count: in.Count, Event: e.ID})
		_, err = s.sendTaskInput(ctx, t, e.Prompt, true, &e, false, nil)
		if err != nil {
			// Only an unretried event is abandoned: if a late no-output end already retried it, the resend owns it.
			_, _ = s.tasks.turns.AbandonInboxEvent(ctx, e.ID)
			s.logf("task %s: inbox %s not sent to its agent: %v", t.ID, in.Item, err)
		} else {
			in.ToAgent = "sent"
			s.logf("task %s: inbox %s sent to its agent", t.ID, in.Item)
			// Delivery already recorded the routed feed. A wait before or during the send still needs supervision.
			if cur, ok := s.todoNow(t.ID); active && ok && taskOpen(cur) {
				if v := cur.Supervision; v != nil && (v.StateOf(cur) == "" || v.StateOf(cur) == todobook.ReviewRework) && v.Waits == nil {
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

// currentTaskOf is the task todo id stands for now; the continuation walk lives with the briefs it reads (#43445).
func (s *Service) currentTaskOf(id string) (string, bool) {
	return s.tbriefs.Current(id, func(todoID string) (known, open bool) {
		t, ok := s.todoNow(todoID)
		return ok, ok && taskOpen(t)
	})
}

func (s *Service) followContinuations(ctx context.Context, items []ledger.Ref) {
	writes := s.inboxLinks().FollowContinuations(ctx, items, s.currentTaskOf, s.store(), s.logf)
	s.inbox.SaveWrites(ctx, writes, "its link to the task that carries on its closed one")
}

// taskOpen: t is neither done nor cancelled.
func taskOpen(t Todo) bool { return t.DoneAt == nil && !t.Cancelled() }

// inboxSignalHolds: an inbox signal about task t is told its supervisor: t is open and supervised by a conversation, and
// does not wait for the owner's decision.
func (s *Service) inboxSignalHolds(t Todo) bool {
	v := t.Supervision
	return v != nil && t.DoneAt == nil && v.StateOf(t) != todobook.ReviewNeedsUser && !s.agentSupervised(t)
}

func inboxSignal(n inboxlink.News) superviseSignal {
	return superviseSignal{Todo: n.Todo(), Kind: sigInbox, Key: n.Key(), Inbox: n.Inbox()}
}

// inboxItemSendable reports whether an inbox item about t may reach a model prompt now: it is not another task's PR
// (unreadable PR roles are an error) and passes the current visibility check.
func (s *Service) inboxItemSendable(ctx context.Context, t Todo, in *prompts.SuperviseInbox) (bool, error) {
	foreign, err := s.inboxForeignPRChecked(ctx, t, in.Item, s.inboxLinks().PRsNow(in.Item, in.URL, in.PRs...))
	if err != nil {
		return false, err
	}
	if foreign {
		return false, nil
	}
	return s.inboxSignalAllowed(ctx, in.Item)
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
