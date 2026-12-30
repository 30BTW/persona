package assistant

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larkhost"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Decision deadlines (#3127, docs/assistant/todos.md "Decision deadlines"): a decision that waits for the owner — a supervised task's needs_user, or an ask_user question — may carry a recommended default and a deadline, and say whether it can be undone. When the deadline passes with no answer, a reversible one takes the recommendation as the owner's OK would and records on its to-do that it was taken by default; one that cannot be undone (deleting, sending to other people, spending money, production changes) is never taken: the owner is reminded once and it keeps waiting. Without a deadline nothing changes.

// decisionSweepEvery is how often deadlines are looked at (acceptLoop). A variable for the tests.
var decisionSweepEvery = time.Minute

// askInlineSlack is how early before its deadline an ask_user card may end and still be answered with its default by the tool itself (the card is set to end at the deadline). A variable for the tests.
var askInlineSlack = 5 * time.Second

// Older task decisions may recommend an action only the owner can perform. Outside decisions deliver the option to its source, so the source's label does not make it a hub terminal action.
func manualTerminalRecommendation(a *acceptance.Ask, agents []TodoAgent) bool {
	return a.OutsideID == "" && a.IsDecision() && terminalResumeLabel(a.Recommend, agents)
}

// directionDecisionWaits says the owner keeps a decision with this why_owner waiting (assistant.direction_decisions_wait, #49379): one about priority or acceptance is not taken by default, and its deadline only reminds. It is read when a decision is raised, shown and due, so a switch covers the ones already waiting. Not acceptance.NeverDefault: the decision can still be undone, and every other rule about it stays.
func (s *Service) directionDecisionWaits(ctx context.Context, why string) bool {
	return decisionCardSource(why) == cardDecisionDirection && set(s.settings(ctx).DirectionDecisionsWait)
}

func askDeadlineText(a *acceptance.Ask, l i18n.Lang, loc *time.Location, now time.Time, agents []TodoAgent, waits bool) string {
	return a.DeadlineText(l, loc, now, manualTerminalRecommendation(a, agents), decisionCardSource(a.WhyOwner) == cardDecisionDirection, waits)
}

// sweepDecisionDeadlines handles every decision whose deadline passed unanswered: the supervised tasks' and the questions' that became to-dos.
func (s *Service) sweepDecisionDeadlines(now time.Time) {
	s.sweepAgentDecisionReplies()
	// A reversible default may fire at its deadline. Irreversible reminders older than the recheck age are held here, then the age sweep returns those facts to the supervisor before any held-decision push can reach the owner.
	s.sweepDecisionAges(now, s.sweepTaskDeadlines(now)...)
	s.sweepWaitingDecisions(now)
	s.sweepAskDeadlines(now)
}

// goSweepDecisionDeadlines runs sweepDecisionDeadlines off acceptLoop (a send to an agent being resumed can take minutes), one sweep at a time: a tick that finds one still running is skipped.
func (s *Service) goSweepDecisionDeadlines(now time.Time) {
	if !s.deadlineSweeping.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer s.deadlineSweeping.Store(false)
		s.sweepDecisionDeadlines(now)
	}()
}

// sweepTaskDeadlines: a reversible decision past its deadline takes its recommendation (acceptTryAs, by default); one that cannot be taken by the hub is marked handled and reminded once (remindOverdue), unless it goes back to its supervisor now. It returns the tasks whose default is due but waits for the settings to be read (handleTaskDeadline).
func (s *Service) sweepTaskDeadlines(now time.Time) (unread []string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := s.ensureTodosLoaded(ctx); err != nil {
		s.logf("decision deadlines: load tasks: %v", err)
		return
	}
	due := s.accept.DeadlinesDue(ctx, now)
	for _, id := range slices.Sorted(maps.Keys(due)) {
		if s.supervisorSettlePending(id, now) {
			continue // the owner's exact choice is on its way (decision_supervisor_reply.go): no default meanwhile
		}
		if f := s.deadlineDefaultHook; f != nil {
			f(id)
		}
		if s.handleTaskDeadline(ctx, id, due[id], now) {
			unread = append(unread, id)
		}
	}
	return unread
}

// handleTaskDeadline rechecks the to-do and the selected round under the same action lock as a card answer. Keep the lock through delivery so an answer or replacement review cannot slip between recording a deadline and its reminder. Unread: the default of a priority or acceptance decision is due, but no settings were read since the manager started, so whether the owner keeps it waiting (directionDecisionWaits) is not known. Nothing about the round changes then, however long that lasts: no default, no reminder, and not handed back for its age, which would end its default (sweepDecisionAges skips it). It stays with the owner, who can answer it. The first sweep that reads the settings does what they say.
func (s *Service) handleTaskDeadline(ctx context.Context, id string, asked, now time.Time) (unread bool) {
	turn := s.accept.BeginTurn(id)
	defer turn.End()
	if s.supervisorSettlePending(id, now) {
		return
	}
	t, ok := s.todoNow(id)
	if !ok {
		return
	}
	a, due, takes := s.accept.DefaultDue(ctx, id, asked, now, taskFacts(t))
	if !due || takes && decisionCardSource(a.WhyOwner) == cardDecisionDirection && s.ensureSettingsReadable(ctx) != nil {
		return due
	}
	waits := takes && s.directionDecisionWaits(ctx, a.WhyOwner)
	if takes && !waits && !manualTerminalRecommendation(&a, t.Agents) {
		result, err := s.acceptTryAsDismissalLocked(ctx, id, "", asked, true)
		switch {
		case err != nil:
			// A failed delivery keeps the deadline handled: the owner decides instead.
			s.logf("task %s: deadline passed, the recommendation did not reach the agent: %v", id, err)
			s.remindOverdue(ctx, id, asked, now)
		case result.taken:
			s.logf("task %s: deadline passed unanswered: recommendation taken by default", id)
		}
		return
	}
	dismissed, dismissErr := s.dismissals.Dismissed(ctx, t.ID, currentDecisionReview(t))
	if !waits && (dismissErr != nil || dismissed || decisionRecheckDue(&a, now)) {
		return // non-executable defaults wait for fresh facts before reminding the owner; Don't handle silences this reminder, too
	}
	if handled, err := s.accept.DeadlineHandled(ctx, id, asked, now, taskFacts(t)); !handled || dismissErr != nil || dismissed || waits && s.decisionGoesBack(ctx, &t, &a, now) {
		if err != nil {
			s.logf("task %s: deadline: save: %v", id, err)
		}
		return // one that waits is handled even without a reminder: switching the setting off later takes nothing
	}
	s.logf("task %s: deadline passed without an executable default: reminded, not taken", id)
	s.remindOverdue(ctx, id, asked, now)
	return false
}

// remindOverdue reminds the owner of task id's decision that cannot be undone and is past its deadline: the decision push again (it says it is overdue), and its card again when it had one.
func (s *Service) remindOverdue(ctx context.Context, id string, asked, now time.Time) {
	held, _ := s.accept.Ask(id)
	if receipt, _ := s.pushDecisionAbout(ctx, id, asked); receipt != nil && !s.attentionMode().HoldsDecisions(ctx) && s.accept.EndWait(ctx, id, asked, now) {
		s.askChanged(ctx)
		if t, ok := s.todoNow(id); ok { // one still held for a briefing is not pushed a second time, and told as when it is
			s.tellMainOfHeld(ctx, t, &held)
		}
	}
	a, err := s.askRound(ctx, id, asked.Format(timeKeyLayout))
	if err != nil || a == nil || a.MessageID == "" || a.DueAt.IsZero() || a.AgentReply != nil {
		return
	}
	if f, ready := s.chat().Features(ctx); !ready || !f.Reports {
		return
	}
	t, ok := s.todoNow(id)
	if !ok || a.Ended(taskFacts(t), "") || a.Stale(taskFacts(t)) || ownerDecisionReturned(t.Supervision) {
		return
	}
	visualUpdated, prepErr := s.prepareAskCard(ctx, t, a)
	if prepErr != nil {
		s.logf("task %s: acceptance story preparation: %v", id, prepErr)
		return
	}
	mid, err := s.chat().Post(ctx, larkhost.Target{}, "", s.acceptCard(ctx, t, *a, true), askSummary(s.botLang(ctx), a), "")
	if err != nil {
		s.accept.CardPrepared(ctx, id, a, visualUpdated)
		s.logf("task %s: deadline reminder: %v", id, err)
		return
	}
	s.accept.OverduePosted(ctx, id, a, mid, visualUpdated)
}

// ---- ask_user ----

// askTodoDeadlineDue: question a's to-do is past its deadline, unanswered and not handled yet, or its default was being sent when the assistant stopped (ByDefault, not answered, no claim held any more).
func askTodoDeadlineDue(a askTodo, now time.Time) bool {
	if a.Deadline.IsZero() || !a.AnsweredAt.IsZero() || !a.DroppedAt.IsZero() || !a.AskerClosedAt.IsZero() ||
		a.Held(now) || now.Before(a.Deadline) {
		return false
	}
	return a.DueAt.IsZero() || a.ByDefault
}

// sweepAskDeadlines handles the questions' to-dos past their deadline (askTodoDue): a question whose deadline came after its card's wait, or one the hub restarted over.
func (s *Service) sweepAskDeadlines(now time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	b := &s.askTodos
	b.Lock()
	if !s.loadAskTodosLocked(ctx) {
		b.Unlock()
		return
	}
	var due []string
	for _, a := range b.List() {
		// A sweep's period after the deadline: until then ask_user, if it still waits, answers it itself (askExpiredResult).
		if askTodoDeadlineDue(a, now) && !now.Before(a.Deadline.Add(decisionSweepEvery)) {
			due = append(due, string(a.TodoID))
		}
	}
	b.Unlock()
	for _, id := range due {
		if t, ok := s.todoNow(id); !ok || t.DoneAt != nil {
			continue // closed by the owner meanwhile: askTodoClosed told the conversation
		}
		s.askTodoDue(ctx, id, false, now)
	}
}

// askTodoDue handles question to-do id past its deadline. Reversible: each question's recommended option is recorded on the to-do as taken by default, the to-do closes, and the choices go to the conversation that asked (inline: the caller returns them as ask_user's answer instead, the tool still waiting). Not reversible: the owner is reminded once and it keeps waiting. The choices taken (nil: none were).
func (s *Service) askTodoDue(ctx context.Context, id string, inline bool, now time.Time) []askChoice {
	run, err := s.readTodoRun(ctx, id)
	if err != nil {
		return nil
	}
	b := &s.askTodos
	b.Lock()
	if !s.loadAskTodosLocked(ctx) {
		b.Unlock()
		return nil
	}
	records := b.List()
	i := slices.IndexFunc(records, func(a askTodo) bool { return string(a.TodoID) == id })
	if i < 0 || !askTodoDeadlineDue(records[i], now) {
		b.Unlock()
		return nil
	}
	prev := records[i]
	if prev.DueAt.IsZero() {
		records[i].DueAt = now.UTC()
	}
	if prev.Reversible {
		records[i].ClaimedAt, records[i].ByDefault, records[i].ClaimedRun = now.UTC(), true, run // claimed: an answer of the owner's now is not sent too
	}
	if err := s.saveAskTodosLocked(ctx); err != nil {
		records[i] = prev
		b.Unlock()
		s.logf("ask_user to-do %s: deadline: save: %v", id, err)
		return nil
	}
	a := records[i]
	b.Unlock()
	s.snapshotStale()
	if a.Reversible {
		// a default being sent takes its ask off the list (#18758); a reminder leaves the listed ask as it was
		s.askChanged(ctx)
	}
	t, _ := s.todoNow(id)
	l, loc := s.lang(ctx), s.location(ctx)
	if !a.Reversible {
		s.logf("ask_user to-do %s: deadline passed on a question that cannot be undone: reminded, not taken", id)
		// The owner's own decision, past its deadline: P0 even in the hub's low-distraction mode.
		s.push(withCard(ctx, askDeadlineCardSource(a)), Notification{Subtitle: "Persona", DeviceID: s.settings(ctx).MachineID,
			Title: i18n.T(l, "assistant-ask_todo.overdue_title"),
			Body:  clip(oneLine(t.Title), 120) + "\n" + askround.CardDeadlineText(l, loc, a.Deadline, false, a.RecommendsGrant(), now),
			Level: assistantwire.LevelP0, RelatedKey: "ask-overdue:" + id + "@" + a.Deadline.UTC().Format(time.RFC3339)})
		return nil
	}
	reason := askround.DefaultReason(l, loc, a.Deadline)
	var choices []askChoice
	for j, q := range a.Questions {
		if j < len(a.Recommends) {
			choices = append(choices, askChoice{Question: q, Choice: a.Recommends[j], Reason: reason})
		}
	}
	// The close must win before any default-taken evidence is recorded. An inline caller gets no choices on failure;
	// an asynchronous caller still gets its original send result, but a failed close returns the question to the owner.
	record := func(ctx context.Context) bool {
		if err := askround.FinishDefault(
			func() {
				if st := s.todoDB(); st != nil {
					for _, c := range choices {
						at := decisionNow()
						// The hub's call at the deadline, not the owner's (an agent's source): not handed to askTodoDecided again.
						if ok, err := s.insertDecision(ctx, st, db.TodoDecisionRow{ID: "dec_" + randomHex(8), TodoID: id, Question: decisionText(c.Question),
							Choice: decisionText(c.Choice), Reason: reason, Source: db.DecisionAgent, CreatedAt: at}); err != nil {
							s.logf("ask_user to-do %s: default decision: %v", id, err)
						} else if ok {
							s.decisionsChanged(ctx, id, at)
						}
					}
				}
				s.recordLateAnswer(a, choices, proto.AnsweredByDefault, reason)
			},
			func() error { return s.closeAskTodo(ctx, id) },
			func() { s.settleAskClaim(ctx, id, true) },
		); err != nil {
			s.askDefaultFailed(ctx, id)
			return false
		}
		s.logf("ask_user to-do %s: deadline passed unanswered: recommended options taken by default", id)
		return true
	}
	if inline {
		if !record(ctx) {
			return nil
		}
		return choices
	}
	go func() { // the send may wait on the node
		send, cancel := context.WithTimeout(context.Background(), askDefaultSendWait)
		err := s.tellAsker(send, a, cmp.Or(t.Title, id), askround.AnswerTo(a, s.location(send), choices, false, false, true))
		cancel()
		// Recording the outcome gets a context of its own: a send that ran out of time has spent its context, and the
		// saved claim and the owner's reminder must not be lost with it (#22438).
		ctx, done := context.WithTimeout(context.Background(), askDefaultRecordWait)
		defer done()
		if err != nil {
			// Not taken after all, and not tried again: the owner decides instead.
			s.logf("ask_user to-do %s: the default goes nowhere: %v; the owner is reminded", id, err)
			s.askDefaultFailed(ctx, id)
			s.push(withCard(ctx, askDeadlineCardSource(a)), Notification{Subtitle: "Persona", DeviceID: s.settings(ctx).MachineID,
				Title: i18n.T(l, "assistant-ask_todo.overdue_title"), Body: clip(oneLine(t.Title), 120),
				Level: assistantwire.LevelP0, RelatedKey: "ask-overdue:" + id + "@" + a.Deadline.UTC().Format(time.RFC3339)})
			return
		}
		record(ctx)
	}()
	return choices
}

// askDefaultSendWait bounds sending a default to the conversation that asked: the send may wait on the node. askDefaultRecordWait bounds what follows it, as long as the send's bound used to cover both: saving the outcome, the decisions, and the owner's reminder.
var askDefaultSendWait, askDefaultRecordWait = 90 * time.Second, 90 * time.Second

func askDeadlineCardSource(a askTodo) string {
	if cardCategoryOf(a.CardSource) != cardCatNone {
		return a.CardSource
	}
	return cardDecisionDeadline
}

// askDefaultFailed: question to-do id's default could not be sent: it is no default any more (its deadline stays handled) and the claim is given back, so the owner's own decision still goes.
func (s *Service) askDefaultFailed(ctx context.Context, id string) {
	b := &s.askTodos
	b.Lock()
	if i := slices.IndexFunc(b.List(), func(a askTodo) bool { return string(a.TodoID) == id }); i >= 0 {
		records := b.List()
		records[i].ByDefault = false
	}
	b.Unlock()
	s.settleAskClaim(ctx, id, false)
	// back on the list as the owner's, never taken by default now: an open list reads it again (#18758)
	s.askChanged(ctx)
}

// askExpiredResult is ask_user's answer once its card expired unanswered and became question to-do t. Past a reversible deadline: its recommended options, taken by default. Otherwise that it waits as a to-do, saying when its options are taken by default (a deadline after the card's wait), or that its deadline passed and, as it cannot be undone, nothing was taken.
func (s *Service) askExpiredResult(ctx context.Context, ix proto.Interaction, t Todo, d askround.Deadline) string {
	moved := prompts.QuestionMovedToTodo{TodoID: t.ID, Title: t.Title}
	if d.At.IsZero() {
		return prompts.RenderQuestionMovedToTodo(moved)
	}
	now, loc := time.Now(), s.location(ctx)
	if now.Add(askInlineSlack).Before(d.At) { // the card's wait ended first: the sweep takes it at the deadline
		if d.Reversible {
			moved.DefaultAt = d.At.In(loc).Format("01-02 15:04")
		}
		return prompts.RenderQuestionMovedToTodo(moved)
	}
	// The card waited until the deadline (it may end a moment before it).
	choices := s.askTodoDue(ctx, t.ID, true, maxTime(now, d.At))
	if choices == nil {
		moved.Overdue, moved.OwnerOnly = !d.Reversible, askround.GrantCard(ix)
		return prompts.RenderQuestionMovedToTodo(moved)
	}
	q := prompts.QuestionDefaulted{Deadline: d.At.In(loc).Format("01-02 15:04"), TodoID: t.ID}
	for _, c := range choices {
		q.Choices = append(q.Choices, prompts.AskTodoChoice{Question: c.Question, Choice: c.Choice})
	}
	s.logf("ask_user %s: deadline passed unanswered: answered with its recommended options", ix.ID)
	return prompts.RenderQuestionDefaulted(q)
}

var maxTime = askround.MaxTime
