package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Closing a finished task (docs/assistant/todos.md "Automatic completion", #1092). When a task's agents have all stopped and its receipt
// went out, the judge model reads the task's title, the prompt it was handed out with and what its agents said last,
// and only "done" closes the todo (done_by auto, with why). Anything else — not finished, waiting on someone,
// needing the user, unsure, no model, a model error, an agent whose turn the model service cut off (#1516) — leaves
// it open. A todo the user reopened is not closed again by the same stretch of work. A supervised task (supervise.go)
// is not closed at all: finished, it waits for its supervisor's review. While assistant.done_needs_delivery is on (off
// by default), done also needs the work live and checked (or nothing to ship): one done but held at a PR, merged or off
// by default stays open as undelivered, with where it is held (delivery.go). Every verdict is kept on the todo as its
// check (task_check.go), so an open task can say why it is not done.

const (
	verdictDone    = "done"
	verdictNotDone = "not_done"
	verdictWaiting = "waiting"
	verdictUnsure  = "unsure"
	// verdictUndelivered: done as asked, but its work is not live yet (delivery.go); the hub's own, not the model's.
	verdictUndelivered = "undelivered"
)

// taskDoneTimeout bounds one judgment (reading the replies and the model).
var taskDoneTimeout = 90 * time.Second

// taskDoneRetryAfter is how long a failed judgment waits before it is asked once more.
var taskDoneRetryAfter = 3 * time.Second

var (
	mergedWords  = lazyre.New(`(?i)\bmerged\b|\bsquash(ed)?\b|已合并|合并了|已合入|合入了|自行合并`)
	buildNumbers = lazyre.New(`(?i)testflight[^\n]{0,40}?\d{3,}|构建号?\s*[:：#]?\s*\d{3,}|\bbuild\s*#?\s*\d{3,}`)
)

type taskDoneReply struct {
	prompts.TaskDoneReply
	pr                         string
	otherPR                    bool
	structured                 bool
	claimCurrent, claimEarlier string // unclipped current and earlier-turn claim text
}

func doneSignals(replies []taskDoneReply) turns.TaskDoneSignals {
	m, b := taskapp.ComputeDoneSignals(len(replies), func(i int) (bool, string, bool, string) {
		r := replies[i]
		return r.structured, r.pr, r.otherPR, r.Text
	}, func(t string) bool { return said(mergedWords, t) }, buildNumbers.MatchString)
	return turns.TaskDoneSignals{MergedPR: m, Build: b}
}

func supervisionTimes(v *Supervision) (progKind string, progAt, lastRev time.Time) {
	if v != nil && v.Progress != nil {
		progKind, progAt = v.Progress.Kind, v.Progress.At
	}
	if v != nil && len(v.Reviews) > 0 {
		lastRev = v.Reviews[len(v.Reviews)-1].At
	}
	return
}
func effectiveWorkFor(t Todo, work time.Time, worked bool) (time.Time, bool) {
	if t.Supervision != nil {
		k, at, _ := supervisionTimes(t.Supervision)
		return roundbind.EffectiveReopenedWork(t.ReopenedAt, work, worked, t.Supervision.ResumedAt, k, at)
	}
	return work, worked
}

// autoDoneSkip says why the hub would not judge t now: "" when it would. work is when one of its agents last started
// a turn (worked false: not known, a hub restarted since).
func autoDoneSkip(t Todo, work time.Time, worked bool, oldTurns ...turns.TaskTurn) string {
	work, worked = effectiveWorkFor(t, work, worked)
	state := t.Supervision.StateOf(t)
	if len(oldTurns) > 0 && oldTurns[0].State == turns.Done && oldTurns[0].Work.Equal(work) && t.AutomaticReviewFollowsTurn(oldTurns[0].RecoveredEndAt, oldTurns[0].Work) {
		state = "" // judge the recovered evidence while leaving supervision in place
	}
	return taskapp.AutoDoneSkip(t.Origin, t.Cancelled(), t.DoneAt != nil, state, t.ReopenedAt, work, worked)
}

func (s *Service) autoDoneSkipForWork(ctx context.Context, t Todo, work time.Time, worked bool) string {
	if skip := autoDoneSkip(t, work, worked); skip != "held" {
		return skip
	}
	turn, _, _ := s.tasks.turns.Lookup(ctx, t.ID)
	return autoDoneSkip(t, work, worked, turn)
}

// taskReplies are the last replies of t's active agents: the whole last answer read from the agent's transcript, or
// the session list's clipped last_text when that cannot be read.
func (s *Service) taskReplies(ctx context.Context, t Todo) (out []taskDoneReply, sideTurnBlocked bool, unlinked []turns.UnlinkedPane) {
	multiAgent := taskapp.DistinctActiveAgentCount(len(t.Agents), func(i int) (string, string, bool) {
		if a := t.Agents[i]; a.ReleasedAt == nil && a.DismissedAt == nil {
			if m, ok := s.device(ctx, a.MachineID); ok {
				_, sid, _ := s.resolveTaskSession(ctx, m.ID, a.SessionID)
				return m.ID, sid, true
			}
		}
		return "", "", false
	}) > 1
	for _, a := range t.Agents {
		if a.ReleasedAt != nil || a.DismissedAt != nil {
			continue
		}
		m, ok := s.device(ctx, a.MachineID)
		if !ok {
			continue
		}
		resolved, sid, listed := s.resolveTaskSession(ctx, m.ID, a.SessionID)
		earlier, items, read := s.lastTwoTurns(ctx, m.ID, sid)
		if read && !(multiAgent && taskapp.TurnEndInterrupted(items)) && taskapp.TaskTurnAwaitingAnswer(items) {
			return nil, false, nil // one unfinished agent invalidates the whole task's completion evidence
		}
		if listed && isUnlinkedAgyPane(resolved, items) {
			unlinked = append(unlinked, turns.UnlinkedPane{MachineID: a.MachineID, SessionID: a.SessionID, LinkedAt: a.LinkedAt})
			continue // the list's preview can predate the loss of the pane's binding
		}
		earlier, items = turnread.Answering(earlier, items)
		ask, text := turnread.Exchange(items)
		text = s.taskAnswer(ctx, m.ID, a.SessionID, items, text)
		from, source := taskTurnSource(t, items)
		if source != "" {
			current, ok := s.todoNow(t.ID)
			s.tasks.mu.Lock()
			since := s.tasks.working[t.ID]
			s.tasks.mu.Unlock()
			if report, evidence, valid := freshTaskDoneReport(current, items, since); ok && valid && source != "meeting" {
				text = strings.Join(append([]string{text, report}, evidence...), "\n")
			} else {
				sideTurnBlocked = true
				s.logf("task %s: last turn of %s/%s is a %s turn (from %q) without a done report for this task", t.ID, m.ID, a.SessionID, source, from)
			}
		}
		if text == "" && listed {
			text = strings.TrimSpace(resolved.LastText)
		}
		if multiAgent && read && taskapp.TurnEndInterrupted(items) && (taskapp.TaskTurnAwaitingAnswer(items) || listed && taskapp.NonRunnableStoppedChild(resolved)) {
			text = taskapp.AnnotateInterruptedReply(text, listed && taskapp.NonRunnableStoppedChild(resolved))
		}
		if text == "" {
			continue
		}
		if source == "" && taskapp.SameTaskRequest(ask, t.Notes) {
			ask = "" // the turn that answers the task's own prompt: the prompt is already in the input
		}
		r := taskDoneReply{
			TaskDoneReply: prompts.TaskDoneReply{Machine: m.Name, From: from, Source: source, Ask: clipMiddle(ask, 500), Text: clipMiddle(text, 1500)},
			structured:    t.HasTaskRuntime(), claimCurrent: clipMiddle(text, 20000),
		}
		if !r.structured {
			r.pr = t.PRURL
			if source == "" {
				r.pr = s.ownedReplyPR(ctx, t, m.ID, a.SessionID, text, turnread.ReplyItem(items).TS)
			}
			r.otherPR = replyNamesOtherPR(text, r.pr)
		}
		if ask != "" && source == "" {
			// The user's own follow-up in the task's session (not a side conversation): a short "done?" gets a short "yes,
			// all done"; the report of the work is in the turn before, which the judge reads with it (#3111).
			if _, before := turnread.Exchange(earlier); before != "" && before != text {
				r.Earlier = clipMiddle(before, 1500)
				r.claimEarlier = clipMiddle(before, 20000)
				r.otherPR = r.otherPR || !r.structured && replyNamesOtherPR(before, r.pr)
			}
		}
		out = append(out, r)
	}
	return out, sideTurnBlocked, unlinked
}

// lastTurn reads the latest exchange, not necessarily a user request about the task.
// Completion separately retains and gates its peer/injected provenance.
func (s *Service) lastTurn(ctx context.Context, machine, sid string) (ask, answer string) {
	items, _ := s.lastTurnItems(ctx, machine, sid)
	return turnread.Exchange(items)
}

// lastTurnItems are the items of the agent's latest turn, as the node pages them (from its last user prompt on);
// ok is false when the node could not be asked.
func (s *Service) lastTurnItems(ctx context.Context, machine, sid string) ([]proto.Item, bool) {
	_, items, err := fetchLastTurns(ctx, s, machine, sid, 1)
	return items, err == nil
}

// lastTwoTurns are the items of the agent's turn before its latest one (earlier; none when there is none) and of its
// latest one (last), from one read of its last two turns; ok is false when the node could not be asked.
func (s *Service) lastTwoTurns(ctx context.Context, machine, sid string) (earlier, last []proto.Item, ok bool) {
	earlier, last, err := fetchLastTurns(ctx, s, machine, sid, 2)
	return earlier, last, err == nil
}

func fetchLastTurns(ctx context.Context, s *Service, machine, sid string, turns int) ([]proto.Item, []proto.Item, error) {
	return turnread.FetchLastTurns(ctx, s, machine, sid, turns)
}

var splitLastTurn = turnread.SplitLastTurn

const userStoppedNotice = turnread.UserStoppedNotice

// clipMiddle keeps a long text's first and last n runes: a final answer says what was done first and what is left last.
func clipMiddle(s string, n int) string { return textfmt.ClipMiddle(s, n) }

// judgeTaskDone asks the judge model whether t's work is finished. An error: no model, or no answer to go by.
func (s *Service) judgeTaskDone(ctx context.Context, t Todo) (turns.TaskDoneCheck, error) {
	if current, ok := s.todoNow(t.ID); ok {
		t = current
	}
	brief, hasBrief := s.tbriefs.CommittedOfTodo(s, t.ID)
	requiresDeployment := s.deliveryGateForMode(ctx, brief.CompletionModeNow) == deliveryGateLive
	if t.Phase == assistantwire.TaskPhaseWaiting && (requiresDeployment || !t.ObservedDeploymentWait()) {
		c := turns.TaskDoneCheck{Verdict: verdictWaiting}
		if wait := t.WaitState; wait != nil {
			c.Reason = clip(oneLine(wait.Reason), 40)
			if wait.WaitingOn == assistantwire.WaitUser {
				c.Verdict = turns.VerdictNeedsUser
			}
		}
		return c, nil
	}
	replies, sideTurnBlocked, unlinked := s.taskReplies(ctx, t)
	// The sentinel short-circuit is gated by the #18675 recovery switch: when it is off the sentinel reply goes
	// through the model judge and the historical unsure→supervisequeue.SigUnjudged path, exactly as documented. When every
	// acceptance criterion already has evidence the sentinel stands down to the judge so a finished task completes.
	criteriaMet := t.Supervision != nil && taskapp.AllCriteriaEvidenced(t.Supervision.Criteria)
	if c, ok := taskDoneWithoutModel(replies, sideTurnBlocked, s.sentinelRecoveryEnabled(ctx), criteriaMet); ok {
		if c.ReasonKey == checkReasonNoReply && len(unlinked) > 0 {
			c.ReasonKey = checkReasonAgyUnlinked
			c.Reason = i18n.T(s.lang(ctx), c.ReasonKey)
			c.Unlinked = unlinked
		}
		if sideTurnBlocked {
			c.Reason = i18n.T(s.lang(ctx), c.ReasonKey) // why, not the verdict's own name ("not done: not done")
			s.logf("task %s: side-turn reply without current task completion evidence: left open", t.ID)
		}
		return c, nil
	}
	in := taskDoneInput{Owner: s.owner(ctx), Language: answerLanguage(s.hello(ctx).Locale),
		Delivery: requiresDeployment, Title: t.Title, Notes: t.Notes, Replies: replies}
	if t.HasStructuredDelivery(brief) {
		d := t.Delivery
		if d == nil {
			delivery, err := s.todoDeliveryPRs(ctx, t)
			d = &stages.TodoDelivery{State: stages.DeliveryNone}
			if err != nil || len(delivery) > 0 {
				d.State = stages.DeliveryPR
			}
			var merged []string
			if err == nil {
				merged, err = s.todoPrerequisiteMergedPRs(ctx, t)
			}
			if err == nil && len(merged) > 0 {
				d.State = stages.DeliveryMerged
			}
		}
		in.RuntimeDelivery = d
		p := todobook.PrFacts(t, t.PRURL)
		in.RuntimeMergedPR = p != nil && p.State == "merged" || d.State == stages.DeliveryMerged
	} else {
		pr, otherPR := "", false
		for _, r := range replies {
			if r.pr != "" && r.pr != t.PRURL {
				pr = r.pr
			}
			otherPR = otherPR || r.otherPR
		}
		in.Deployed = func(d stages.TodoDelivery) stages.TodoDelivery {
			if d.State == "" && !otherPR && t.PRURL == "" && pr == "" {
				d.State = stages.DeliveryNone
			}
			return s.gateDelivery(ctx, t, d, pr, otherPR)
		}
	}
	// What it is judged against is its brief (#3822): the owner's words and the criteria as scope changes left them, not
	// the latest hand-over prompt's.
	if hasBrief {
		in.Brief = &brief
	}
	if in.Brief != nil && len(in.Brief.Criteria) > 0 {
		in.Criteria = in.Brief.Criteria
	}
	if t.Supervision != nil {
		if len(in.Criteria) == 0 {
			in.Criteria = t.Supervision.DoneWhen
		}
		// Spot-checking on: the judge records each criterion as delivery evidence; it never accepts or closes the task.
		in.Checks = len(in.Criteria) > 0 && s.reviewSamplePercent(ctx) < 100
	}
	c, err := roundbind.DoSend(ctx, func(mctx context.Context) (turns.TaskDoneCheck, error) {
		return judgeTaskDoneWith(mctx, s.models().DoneModel(mctx), in)
	})
	c.ClaimCurrent, c.ClaimEarlier = collectReplyClaims(replies)
	return c, err
}

// jsonModel is the one call each single-call judge makes (done, delegation, triage): a system and a user text in, a
// JSON answer decoded into out. *ai.Client is the real one; tests and behaviour checks give their own.
type jsonModel interface {
	JSON(ctx context.Context, system, user string, out any) error
}

// taskDoneInput is everything the done judge decides on, read from the todo, its agents and the assistant's
// settings (judgeTaskDone) or written out by a test.
type taskDoneInput struct {
	Owner    string            // how the prompt names the user
	Language string            // the user's language for the reason ("" Chinese, answerLanguage)
	Delivery bool              // assistant.done_needs_delivery
	Title    string            // the todo's title
	Notes    string            // what it was handed out with (clipped here)
	Criteria []string          // a supervised task's done_when
	Replies  []taskDoneReply   // its agents' last replies
	Checks   bool              // also check each criterion and the delivery (supervise_sample.go)
	Brief    *briefs.TaskBrief // what was asked when the work was handed out (task_brief.go); nil: none
	// Deployed checks a delivery said live against the running hub (gateDelivery); nil: as judged.
	Deployed func(stages.TodoDelivery) stages.TodoDelivery
	// RuntimeDelivery is the objective delivery for structured tasks.
	RuntimeDelivery *stages.TodoDelivery
	RuntimeMergedPR bool
}

// taskDoneWithoutModel is the verdict given before any model is asked: a reply from a side conversation with no
// evidence for this task, no reply at all, or a turn the model service cut off. ok false: the model decides.
// sentinelEnabled gates the #18675 whole-reply "No response requested." classification; when false that reply is
// left to the model so the operator off-switch restores the legacy judgment path. criteriaMet (all done_when
// criteria already evidenced) makes the sentinel stand down so the judge can complete the task.
func taskDoneWithoutModel(replies []taskDoneReply, sideTurnBlocked, sentinelEnabled, criteriaMet bool) (c turns.TaskDoneCheck, ok bool) {
	c = turns.TaskDoneCheck{Replies: len(replies), Signals: doneSignals(replies)}
	verdict, reasonKey, sentinelTurn, matched := taskapp.TaskDoneWithoutModel(len(replies), func(i int) string { return replies[i].Text }, schedule.CutOff, sideTurnBlocked, sentinelEnabled, criteriaMet)
	if !matched {
		return c, false
	}
	c.Verdict, c.ReasonKey, c.SentinelTurn = verdict, reasonKey, sentinelTurn
	switch reasonKey {
	case checkReasonSideTurn:
		c.Reason = verdictWords[verdictNotDone]
	case checkReasonNoReply:
		c.Reason = "没读到 Agent 的回复"
	case checkReasonInterrupted:
		c.Reason = interruptedSummary
	}
	return c, true
}

// judgeTaskDoneWith asks m about in and applies the hub's own rules to what it answers: a verdict it made up is
// unsure, the reason is one short line, and while delivery is judged, done with the work not out yet is undelivered.
// It reads nothing else, so a behaviour check can run it on written-out cases.
func judgeTaskDoneWith(ctx context.Context, m jsonModel, in taskDoneInput) (turns.TaskDoneCheck, error) {
	c := turns.TaskDoneCheck{Replies: len(in.Replies), Signals: doneSignals(in.Replies)}
	if in.RuntimeDelivery != nil {
		c.Signals = turns.TaskDoneSignals{MergedPR: in.RuntimeMergedPR}
	}
	system := prompts.RenderTaskDone(prompts.TaskDone{Owner: in.Owner, Delivery: in.Delivery, Checks: in.Checks, Language: in.Language})
	din := prompts.TaskDoneInput{Title: in.Title, Prompt: clipMiddle(strings.TrimSpace(in.Notes), 1500),
		Criteria: in.Criteria, MergedPR: c.Signals.MergedPR, Build: c.Signals.Build}
	for _, r := range in.Replies {
		din.Replies = append(din.Replies, r.TaskDoneReply)
	}
	if b := in.Brief; b != nil { // held to what was asked, not to the latest hand-over prompt (task_brief.go)
		if b.Request != nil {
			din.Asked, din.AskedAt = clipMiddle(b.Request.Text, 600), b.Request.At.UTC().Format("2006-01-02")
		}
		for _, d := range b.Dropped() {
			din.Dropped = append(din.Dropped, d.Criterion)
		}
	}
	input := prompts.RenderTaskDoneInput(din)
	var out struct {
		Verdict  string                `json:"verdict"`
		Reason   string                `json:"reason"`
		Delivery string                `json:"delivery"`
		Gate     string                `json:"gate"`
		Unblock  string                `json:"unblock"`
		Checks   []turns.AutoCheckItem `json:"checks"`
	}
	// This deterministic safety net does not depend on the judge being available. Keep it with the model error so the
	// supervision path can still mark and push an explicit owner action (#5732).
	ownerAction := ""
	if in.RuntimeDelivery == nil {
		for _, r := range in.Replies {
			if action := turnread.OwnerActionLine(r.Text); action != "" {
				ownerAction = action
				break
			}
		}
	}
	if err := m.JSON(ctx, system, input, &out); err != nil {
		if ownerAction != "" {
			c.Verdict, c.Reason = turns.VerdictNeedsUser, clip(oneLine(ownerAction), 40)
		}
		return c, err
	}
	c.Verdict = taskapp.NormalizeDoneVerdict(out.Verdict)
	if d := in.RuntimeDelivery; d != nil {
		c.Verdict, c.Reason = taskapp.ApplyRuntimeDoneRules(c.Verdict, out.Reason, ownerAction, true, in.Delivery, deliveryClosable(d.State))
		if in.Checks {
			c.AutoCheck = autoCheckOf(in.Criteria, out.Checks, d.State)
		}
		if in.Delivery {
			c.Delivery = d
		}
		return c, nil
	}
	c.Verdict, c.Reason = taskapp.ApplyRuntimeDoneRules(c.Verdict, out.Reason, ownerAction, false, false, false)
	// Kept for wire compatibility. A judge may deliver a task for review, never close it (#5732).
	c.WouldClose = false
	if in.Checks || in.Delivery {
		d := judgedDelivery(out.Delivery, out.Gate, out.Unblock)
		if in.Deployed != nil {
			d = in.Deployed(d)
		}
		if in.Checks {
			c.AutoCheck = autoCheckOf(in.Criteria, out.Checks, d.State)
		}
		if in.Delivery {
			if d.State != "" {
				d.At = time.Now()
				c.Delivery = &d
			}
			if c.Verdict == verdictDone && !deliveryClosable(d.State) {
				c.Verdict = verdictUndelivered
			}
		}
	}
	return c, nil
}

// autoFinishTask: t's receipt went out (its agents all stopped). work is when one of them last started a turn. The
// judge records delivery and waiting state when it finds the work finished; it never closes the todo.
func (s *Service) autoFinishTask(t Todo, work time.Time, worked bool) {
	s.autoFinishTaskMode(context.Background(), t, work, worked, true, nil)
}

func (s *Service) autoFinishTaskMode(parent context.Context, t Todo, work time.Time, worked bool, immediateRetry bool, recovery *turns.TaskTurn) {
	// The sweep leaves a turn alone while it is judged (resumeTurn). A service stopped for good judges nothing (the next
	// one judges the turn), and stopped meanwhile, its writes and model calls fail with base (stopTasks).
	base, leave, ok := s.tasks.judging.Track(context.Background(), t.ID)
	if !ok {
		return
	}
	defer leave()
	ctx, cancel := context.WithTimeout(base, taskDoneTimeout)
	defer cancel()
	if skip := s.autoDoneSkipForWork(ctx, t, work, worked); skip != "" {
		if skip == "reopened" {
			s.logf("task %s: reopened by the user and no new turn since: not judged", t.ID)
		}
		sup := false
		if cur, ok := s.todoNow(t.ID); ok {
			sup = cur.Supervision != nil
		}
		s.tasks.turns.RecordJudgment(ctx, t.ID, sup, turns.TaskDoneCheck{}, nil, skip) // nothing to judge: the sweep does not ask again (task_turns.go)
		return
	}
	defer s.tasks.judgments.Begin(t.ID, &s.tasks.judging)() // another look at the same turn waits for this judgment (turnAgain)
	if work, worked = effectiveWorkFor(t, work, worked); !worked {
		work = t.CreatedAt
	}
	if !s.taskCompletionCurrent(ctx, t, work) || recovery != nil && !s.failedJudgmentCurrent(ctx, t, *recovery) ||
		s.tasks.judging.Stopped() { // closed meanwhile: nothing is released (Close)
		return
	}
	e, ok, _ := s.tasks.turns.Lookup(ctx, t.ID)
	if ok && e.Work.Equal(work) && e.DeferredAction() != nil {
		s.resumeDeferredTaskAction(ctx, t, e)
		return
	}
	run, err := s.readTodoRun(ctx, t.ID)
	if err != nil {
		s.logf("task %s: read the round to judge: %v", t.ID, err)
		return
	}
	if s.tasks.judging.Stopped() { // closed meanwhile: no model is asked, and the next service judges the turn
		return
	}
	allowed, immediateRetry := roundbind.TakeJudgeAttempt(parent, immediateRetry)
	if !allowed {
		return
	}
	judgeCtx, j := s.models().BeginJudge(ctx, "done_auto", models.DoneRound(e.JudgeFailures, recovery != nil))
	c, err := s.judgeTaskDone(judgeCtx, t)
	leaseLapsed := func(e error) bool { return errors.Is(e, db.ErrWriterLeaseLost) && !s.tasks.judging.Stopped() }
	defer func() {
		if !leaseLapsed(err) {
			j.CloseAuto(err, c.Verdict == turns.VerdictNeedsUser, c.Verdict == verdictUnsure)
		}
	}()
	if immediateRetry && err != nil && !ai.IsPaused(err) && !ai.IsNotConfigured(err) && !leaseLapsed(err) && ctx.Err() == nil && !s.tasks.judging.Stopped() {
		// One failed call (a model service hiccup, a reply that was no verdict) is asked once more before the task is
		// left unjudged (#3111); no model at all is not asked again.
		s.logf("task %s: done judge: %v (asked again)", t.ID, err)
		if s.tasks.judging.After(ctx, taskDoneRetryAfter) { // a stop ends the wait: not asked (drainInflight)
			j.Finish(err, "retrying", false)
			judgeCtx, j = s.models().BeginJudge(ctx, "done_auto", "immediate")
			c, err = s.judgeTaskDone(judgeCtx, t)
		}
	}
	if s.tasks.judging.Stopped() || leaseLapsed(err) { // stopped or transient lease lapse: defer without counting a judge failure
		return
	}
	c.Run = run
	stateCtx := ctx
	if t.Supervision != nil && err != nil && ctx.Err() != nil {
		// A judge timeout expires its own context. Use a fresh one only to verify that this is still the same stopped
		// stretch and to persist its retry; otherwise the timeout would bypass the service-failure budget entirely.
		var cancelState context.CancelFunc
		stateCtx, cancelState = context.WithTimeout(base, taskDoneTimeout)
		defer cancelState()
	}
	if !s.taskCompletionCurrent(stateCtx, t, work) {
		if cur, ok := s.todoNow(t.ID); !ok || cur.DoneAt != nil {
			s.logf("task %s: closed while judged: judgment dropped", t.ID) // accepted, cancelled or closed by hand (#7539)
		} else {
			s.logf("task %s: work changed while judged: left open", t.ID)
		}
		return
	}
	if recovery != nil {
		if !s.failedJudgmentCurrent(stateCtx, t, *recovery) {
			return
		}
		if (err != nil && c.Verdict != turns.VerdictNeedsUser) || c.ReasonKey == checkReasonNoReply || c.ReasonKey == checkReasonAgyUnlinked {
			s.tasks.turns.DeferProbe(stateCtx, t.ID, *recovery)
			j.Finish(err, "retrying", false)
			return
		}
	} else if deferred, judgedErr := s.tasks.turns.DeferJudgment(stateCtx, t.ID, t.Supervision != nil, work, err); deferred {
		if !s.tasks.judging.Stopped() {
			j.Finish(err, "retrying", false)
		}
		return
	} else {
		err = judgedErr
	}
	if !s.tasks.judging.Stopped() { // a service closed applies none: the next one judges the turn (Close)
		s.applyTaskDone(j.Context(stateCtx), t, work, worked, c, err)
	}
}

// applyTaskDone writes judgment c (err: the judge could not say) of task t, whose agents last started a turn at work
// (worked false: not known): the verdict on the todo, where its delivery is held, and then, once the turn ledger has
// stored the judgment (Ledger.RecordJudgment; unstored: it has not, and none of it follows), what follows a finished stretch of
// work. Every task waits for the main conversation's review or explicit user completion; none is closed here.
// autoFinishTask and Re-check with apply (doneCheckRoute) end here. A task closed since that stretch began
// (accepted, cancelled, closed by hand, or a review that has written its acceptance and not closed the to-do yet)
// gets none of it: the judgment is of work that is over (#7539).
func (s *Service) applyTaskDone(ctx context.Context, t Todo, work time.Time, worked bool, c turns.TaskDoneCheck, err error) (unstored bool) {
	var closed, stored = time.Time{}, false // the round the judgment closes, once the ledger stores it: marked past the lock
	defer markClosed(ctx, s, t.ID, &closed)
	if cur, ok := s.todoNow(t.ID); ok && cur.HasTaskRuntime() && !sameTaskRuntime(t, cur) {
		s.tasks.turns.DiscardJudgment(ctx, t.ID, work, false)
		return
	}
	since, workedNow := effectiveWorkFor(t, work, worked)
	if !workedNow {
		since = t.CreatedAt
	}
	if s.closedSince(t.ID, since) {
		s.logf("task %s: closed since the work judged began: judged %s, dropped", t.ID, cmp.Or(c.Verdict, "with an error"))
		sup := false
		if cur, ok := s.todoNow(t.ID); ok {
			sup = cur.Supervision != nil
		}
		s.tasks.turns.RecordJudgment(ctx, t.ID, sup, turns.TaskDoneCheck{}, nil, "done") // nothing to judge: the sweep does not ask again
		return
	}
	if ai.IsNotConfigured(err) && c.Verdict != turns.VerdictNeedsUser {
		// A missing provider is not a transient judge failure: keep the same localized explanation the settings row shows.
		// A deterministic owner-only action remains actionable without a judge and must reach the visible wait (#5732).
		c = turns.TaskDoneCheck{Verdict: verdictWaiting, Reason: models.Mc(s.lang(ctx), s.models().NoAPIStatus(ctx))}
	}
	if err == nil || ai.IsNotConfigured(err) {
		s.keepTaskCheck(ctx, t, work, c) // why it is (not) done, on the todo (task_check.go)
	}
	if err == nil && c.Delivery != nil && c.Verdict != verdictNotDone {
		if brief, _ := s.tbriefs.CommittedOfTodo(s, t.ID); !t.HasStructuredDelivery(brief) {
			s.writeTaskDelivery(ctx, t.ID, *c.Delivery, true)
		}
	}
	if t.Supervision == nil {
		if _, reporting := s.reporterOf(ctx, t.Origin); reporting {
			// An active reporting conversation deliberately keeps its task unsupervised (#12152): preserve its ordinary
			// quiet completion instead of attaching main here. Other legacy unsupervised tasks join main below (#5732).
			// judgeTaskDoneWith suppresses WouldClose for universal review; this legacy route alone restores main's verdict.
			c.WouldClose = c.Verdict == verdictDone
			sup := false
			if cur, ok := s.todoNow(t.ID); ok {
				sup = cur.Supervision != nil
			}
			if closed, stored = s.tasks.turns.RecordJudgment(ctx, t.ID, sup, c, err, ""); !stored { // no close where it closes the task
				return true
			}
			if err != nil {
				if !ai.IsPaused(err) {
					s.logf("task %s: done judge: %v (left open)", t.ID, err)
				}
				if !s.isOutageCausedUnjudged(ctx, t, c, err) {
					s.settleSupervisedExecution(ctx, t.ID, c.Run)
				}
				return
			}
			if !c.WouldClose {
				s.logf("task %s: not closed: %s (%s)", t.ID, c.Verdict, c.Reason)
				if !s.isOutageCausedUnjudged(ctx, t, c, nil) {
					s.settleSupervisedExecution(ctx, t.ID, c.Run)
				}
				return
			}
			reason := c.Reason
			if reason == "" {
				reason = models.Mc(s.lang(ctx), doneReasonFallback)
			}
			if !worked {
				work = t.CreatedAt
			}
			ok, err := s.finishCurrentTask(ctx, t.ID, reason, work, c.Run)
			switch {
			case err != nil:
				var hold *taskCloseHoldError
				if errors.As(err, &hold) {
					s.tasks.turns.SaveDeferred(ctx, t.ID, work, c, assistantwire.DeferredTaskAction{
						Close: true, DeferUntil: s.taskInputDeadline(ctx, t),
					})
				}
				s.logf("task %s: auto done: %v", t.ID, err)
			case ok:
				s.logf("task %s: done (auto): %s", t.ID, reason)
				s.taskClosedReport(t, reason)
			default:
				s.logf("task %s: changed while judged: left as it is", t.ID)
			}
			return
		}
		// Tasks created before universal supervision still join the main conversation instead of being closed (#5732).
		main := s.settings(ctx).Main
		if main == "" {
			// Without a reviewer, leave the turn unjudged so the same completed work reaches main after settings recover.
			s.logf("task %s: no main conversation to review delivery; left unjudged", t.ID)
			return
		}
		if err := s.superviseTodo(ctx, t.ID, main, nil, 0); err != nil {
			// Leave the turn unjudged so the next sweep can attach this legacy delivery and tell main after the
			// store recovers. Marking it now would strand an open task without anybody allowed to review it (#5732).
			return
		}
		if current, ok := s.todoNow(t.ID); ok {
			t = current
		}
	}
	if err == nil && c.Verdict == verdictDone {
		c.DeliveryVerification = verifyTaskDoneDelivery(ctx, s, t, c, since)
	}
	s.tasks.completionMu.Lock()
	defer s.tasks.completionMu.Unlock()
	if !s.taskWorkCurrent(t.ID, work) {
		return
	}
	checkWork := work
	if !worked {
		work = t.CreatedAt
	}
	// Restore the wait before the side-turn judgment can raise a supervisor signal.
	if err == nil && worked && c.Verdict == verdictNotDone && c.ReasonKey == checkReasonSideTurn {
		s.restoreParkAfterSideTurn(ctx, t.ID, work)
	}
	if err == nil && c.Verdict == verdictDone && t.Supervision.StateOf(t) != todobook.ReviewUserCheck &&
		t.Supervision.Supervisor != "" && t.Origin != "" && !s.agentSupervised(t) &&
		s.supervisionAllowed(ctx, superviseSignal{Kind: supervisequeue.SigReview}) {
		if until := s.taskInputDeadline(ctx, t); s.taskActivityNow().Before(until) &&
			s.tasks.turns.SaveDeferred(ctx, t.ID, work, c, assistantwire.DeferredTaskAction{
				DeferUntil: until, Parent: t.Supervision.Supervisor, ResultID: assistantwire.TaskResultID(randomHex(12)), Round: t.Supervision.Round,
			}) {
			s.logf("task %s: review deferred until %s (recent owner input)", t.ID, until.UTC().Format(time.RFC3339))
			s.todosChanged(ctx)
			return // its round closes once the review is asked for (resumeDeferredTaskAction)
		}
	}
	if c.Verdict == turns.VerdictNeedsUser && !s.noteOwnerWait(ctx, t, work, c.Reason, c.Run) {
		// Do not mark the turn judged before its owner wait exists: recovery must apply this same work again after
		// the supervision store returns. A successful write makes the second note below idempotent, push included.
		return true
	}
	if c.DeliveryVerification != nil {
		keepTaskCheckLocked(ctx, s, t, checkWork, c)
	}
	if cur, ok := s.todoNow(t.ID); ok && t.Supervision != nil && cur.Supervision != nil && (cur.Supervision.Round != t.Supervision.Round || !roundbind.SameReviewTimes(cur.Supervision.Reviews, t.Supervision.Reviews, func(r TaskReview) time.Time { return r.At })) {
		return true // a review came since the task was read for this judgment (a rework, a park): its round is over
	}
	c.Work = work
	sup := false
	if cur, ok := s.todoNow(t.ID); ok {
		sup = cur.Supervision != nil
	}
	if closed, stored = s.tasks.turns.RecordJudgment(ctx, t.ID, sup, c, err, ""); stored { // on its ledger before its signal: judged once, told once
		if s.tasks.turns.Follow(t.ID, func() bool { return s.superviseJudged(ctx, t, work, c, err) }) { // never closed here: its supervisor reviews it (supervise.go)
			s.tasks.turns.JudgmentFollowed(ctx, t.ID, time.Time{})
		}
	}
	return !stored
}

// doneCheckRoute: POST /api/v1/todos/{id}/done-check runs the judgment on a todo as it is and answers it. Without
// apply nothing is written (for looking into why a task was or was not closed). With {"apply": true} (Re-check, #4867)
// it first moves the task's stage and delivery from its agents' last replies, as their turn's end would have
// (advanceFromLastReplies: for a turn end the hub missed), then writes the judgment as a finished stretch of work's is
// (applyTaskDone), when the hub would judge it at all (no skip) and its agents are still: applied says whether it did.
func (s *Service) doneCheckRoute() {
	s.handleTodoAndTask("POST /api/v1/todos/{id}/done-check", assistantwire.RouteTaskDoneCheck, func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot judge todos"))
			return
		}
		if err := s.ensureTodosLoaded(r.Context()); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, errors.New("todos service unavailable"))
			return
		}
		id := r.PathValue("id")
		t, ok, err := s.todo(r.Context(), id)
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, errors.New("todos service unavailable"))
			return
		}
		if !ok {
			apierr.Write(w, http.StatusNotFound, db.ErrTodoNotFound)
			return
		}
		var in struct {
			Apply bool `json:"apply"`
		}
		if r.ContentLength != 0 {
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&in); err != nil && !errors.Is(err, io.EOF) {
				apierr.Write(w, http.StatusBadRequest, err)
				return
			}
		}
		ctx, leave, ok := s.tasks.judging.Track(r.Context(), id) // the drain waits for it; stopped, its writes fail
		if !ok {
			apierr.Write(w, http.StatusServiceUnavailable, errors.New("todos service unavailable")) // stopped for good (stopTasks)
			return
		}
		defer leave()
		s.tasks.mu.Lock()
		work, worked := s.tasks.working[id]
		s.tasks.mu.Unlock()
		ctx, cancel := context.WithTimeout(ctx, taskDoneTimeout)
		defer cancel()
		apply := in.Apply && autoDoneSkip(t, work, worked) == "" && s.taskRuntimeSettled(ctx, t)
		if apply {
			s.advanceFromLastReplies(ctx, t)
			if cur, ok := s.todoNow(id); ok {
				t = cur
			}
		}
		var run *db.TodoRun
		if apply {
			var err error
			run, err = s.readTodoRun(ctx, t.ID)
			if err != nil {
				todoErr(w, err)
				return
			}
		}
		judgeCtx, j := s.models().BeginJudge(ctx, "done_manual", "first")
		c, err := s.judgeTaskDone(judgeCtx, t)
		j.Done(err, c.Verdict == turns.VerdictNeedsUser, c.Verdict == verdictUnsure)
		c.Run = run
		if err != nil && c.Verdict != turns.VerdictNeedsUser {
			// An explicit owner action is deterministic and must still be applied; every other model error leaves the
			// judgment indeterminate (#5732).
			apierr.Write(w, http.StatusBadGateway, err)
			return
		}
		c.Skip = autoDoneSkip(t, work, worked)
		if c.Skip != "" {
			c.WouldClose = false
		}
		applied := false
		if apply && c.Skip == "" {
			since := work
			if !worked {
				since = t.CreatedAt
			}
			if s.taskCompletionCurrent(ctx, t, since) && !s.tasks.judging.Stopped() { // nothing started or changed while it was judged
				actx, release := s.tasks.judging.Detach(ctx, taskDoneTimeout) // not ended by the request's end, only by a stop
				c.FreshDeliveryGate = true
				applied = !s.applyTaskDone(actx, t, since, worked, c, nil)
				release()
			}
		}
		if c.ReasonKey == checkReasonAgyUnlinked {
			c.Reason = i18n.T(s.requestLang(r), c.ReasonKey)
		}
		if !in.Apply {
			apierr.WriteJSON(w, c)
			return
		}
		out := struct {
			turns.TaskDoneCheck
			Applied bool   `json:"applied"`
			Stage   string `json:"stage,omitempty"`
		}{TaskDoneCheck: c, Applied: applied}
		if cur, ok := s.todoNow(id); ok {
			out.Stage = cur.DisplayStage(currentDelivery(cur))
		}
		apierr.WriteJSON(w, out)
	})
}

// advanceFromLastReplies moves task t's stage and delivery from its agents' last replies, as the end of their turn
// does (advanceTaskReply: a PR link, merged, deployed and verified words, any "deployed" checked against the running
// hub), and asks for the deployed work to be verified as that does. For Re-check with apply: a turn whose end the hub
// did not see (a restart in the middle of it) moved nothing, and the session list's last words are clipped.
func (s *Service) advanceFromLastReplies(ctx context.Context, t Todo) {
	for _, a := range t.Agents {
		if a.ReleasedAt != nil || a.DismissedAt != nil {
			continue
		}
		m, ok := s.device(ctx, a.MachineID)
		if !ok {
			continue
		}
		text := ""
		var replyAt time.Time
		resolved, sid, listed := s.resolveTaskSession(ctx, m.ID, a.SessionID)
		if items, read := s.lastTurnItems(ctx, m.ID, sid); read {
			if listed && isUnlinkedAgyPane(resolved, items) {
				continue
			}
			_, text = turnread.Exchange(items)
			for i := len(items) - 1; i >= 0; i-- {
				if it := items[i]; it.Role == "assistant" && it.Kind == proto.KindText && strings.TrimSpace(it.Text) == text {
					replyAt = it.TS
					break
				}
			}
		}
		if text == "" && listed && !strings.HasSuffix(resolved.LastText, "…") {
			text = strings.TrimSpace(resolved.LastText)
			replyAt = resolved.UpdatedAt
		}
		if text == "" {
			continue
		}
		if cur, ok := s.todoNow(t.ID); ok {
			t = cur
		}
		if s.advanceTaskReplyAt(ctx, t, m.ID, a.SessionID, text, replyAt) {
			s.tasks.judging.Go(ctx, t.ID, func(ctx context.Context) { s.askAcceptance(ctx, t, m.ID, a.SessionID, text) }) // deployed: verified, by the supervising assistant or the owner
		}
	}
}
