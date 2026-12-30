package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistant/settings/standing"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/proto"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// ---- scope changes and the clock (#3822) ----
//
// After a task is handed out, what done means changes in one way only: an entry in its brief's log (task_scope, or
// agent_supervise / agent_send with a task on one's own task, which go through the same code). The entry says what
// changed and why, and leaves the criteria and expected time in effect; the brief itself stays as it was written. A
// change that adds a step only the owner may allow (irreversible, or seen by other people) is refused unless the
// owner's own message started the turn that makes it, and that message is kept on the entry.
//
// The clock: a brief past max(expect_minutes × 3, a day) since it was handed out (or since its latest scope change)
// with no end raises one overdue signal to its supervisor, recorded in the log; a scope change starts the clock again.

// sigOverdue: the task's brief passed its clock with no end (briefClock).
const sigOverdue = "overdue"

// sigEstimateDue: an explicit task_plan/task_scope expect_minutes checkpoint reached its review point (briefClock).
// Automatic (system_default / learned) estimates remain passive metadata and do not wake supervisors (#21126).
const sigEstimateDue = "estimate_due"

const (
	briefCompletionReport = "report_to_supervisor"
	briefCompletionReview = "task_review"
	briefCompletionJudge  = "judge"
)

// scopeRisk are the risky words text adds that were not part of the work as known: the words of a step only the owner
// decides (ownerOnlyWords) that text names to be done (not after a negation) and known does not, and the supervisor's
// own steps (the rest of cardpolicy.RiskyWords) that known holds off (names only after a negation).
func scopeRisk(text, known string) []string {
	text, known = strings.ToLower(text), strings.ToLower(known)
	var out []string
	for _, w := range riskyWordsIn(text) {
		if !mentionedToDo(text, w) || mentionedToDo(known, w) {
			continue
		}
		// A step that is the supervisor's (merge, deploy…) is added freely, unless the owner's words on record hold it
		// off ("do not merge; stop at a PR"): that is their decision, and only they change it.
		if !slices.Contains(ownerOnlyWords, w) && !strings.Contains(known, w) {
			continue
		}
		out = append(out, w)
	}
	return out
}

// addedDeliverySteps lets scopeRisk see new merge or deploy obligations even if the change summary names only a mode.
func addedDeliverySteps(floor string, before, after assistantwire.CompletionMode) string {
	if after == "" {
		return ""
	}
	next := taskapp.EffectiveDeliveryGate(floor, after)
	previous := taskapp.EffectiveDeliveryGate(floor, before)
	var steps string
	if previous == deliveryGateOff && next != deliveryGateOff {
		steps += "\nmerge 合并 合入" // i18n-ignore: input for scopeRisk
	}
	if next == deliveryGateLive && previous != deliveryGateLive {
		steps += "\ndeploy 部署 上线" // i18n-ignore: input for scopeRisk
	}
	return steps
}

// ownerOnlyWords are the risky words (cardpolicy.RiskyWords) naming a step only the owner decides: speaking for them to other people (3), spending their money (4), deleting
// what is theirs (5). Merging, pushing, releasing and deploying work the owner ordered belong to the supervisor: a
// deploy with a backup and an automatic rollback is reversible, so it is not the owner's, and a task's scope may add
// it without asking anyone.
var ownerOnlyWords = []string{"发消息", "回复", "评论", "comment", "send", "发送", "提审", "删除", "delete", "购买", "付费", "续费", "充值"} // i18n-ignore: matched

// ownerOnRecord is what the owner already said that bears on task t, for scopeRisk's known text: the decisions the
// owner made on it and its continuation ancestors (by hand, on a card, in its thread; not an agent's, not one pulled
// out of a reply) and the standing authorizations they granted (their actions and words). What is on record is not
// asked again, and the owner is never asked to register it once more.
func (s *Service) ownerOnRecord(ctx context.Context, t Todo) string {
	var b strings.Builder
	if st := s.todoDB(); st != nil {
		for _, id := range s.tbriefs.ContinuationTodos(t.ID) {
			rows, err := st.ListTodoDecisions(ctx, id, false)
			if err != nil {
				continue
			}
			for _, r := range rows {
				switch r.Source {
				case db.DecisionManual, db.DecisionCard, db.DecisionThread:
					b.WriteString("\n" + r.Question + "\n" + r.Choice)
				}
			}
		}
	}
	if all, err := standing.Read(ctx, s); err == nil {
		for _, a := range all.Authorizations {
			b.WriteString("\n" + strings.Join(a.Actions, " ") + "\n" + a.Quote)
		}
	}
	return b.String()
}

// ownerStepRoute is where conversation by takes a step only the owner may allow: a direction lead hands it to the main
// conversation (which batches what the owner must decide), never to the owner directly; the main conversation asks
// the owner, with what they said before, what is new and its recommendation.
func (s *Service) ownerStepRoute(ctx context.Context, by string) string {
	if s.isMain(ctx, by) {
		return "Ask the owner (ask_user, or task_review needs_user), with what they said before, what is new and what you " +
			"recommend, and call task_scope again in the turn their answer starts"
	}
	return "Hand it to the main conversation (conversation_send, or task_review needs_user) with the owner's words, what is " +
		"new and what you recommend; do not ask the owner yourself"
}

// taskScopeTitleMax bounds an optional title update through task_scope (aligned with inboxTodoTitleMax).
const taskScopeTitleMax = inboxTodoTitleMax

// cleanScopeTitle normalizes an optional task_scope title to a single line. Empty or whitespace-only input returns
// ("", nil) to keep the existing title unchanged; non-whitespace control characters or titles longer than
// taskScopeTitleMax characters are rejected.
func cleanScopeTitle(raw string) (string, error) {
	for _, r := range raw {
		if unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\r' {
			return "", errors.New("title contains invalid control characters")
		}
	}
	title := oneLine(raw)
	if title == "" {
		return "", nil
	}
	if n := utf8.RuneCountInString(title); n > taskScopeTitleMax {
		return "", fmt.Errorf("title is too long (%d characters; max %d)", n, taskScopeTitleMax)
	}
	return title, nil
}

// scopeChange changes the fields it supplies. Approval is the owner's message that started the turn making the change.
type scopeChange struct {
	briefs.TaskContract
	By, Change, Why       string
	Title                 string
	DoneWhen              []string
	Expect                int
	Approval              *briefs.BriefRequest
	DecisionID            string
	executionSummary      *string
	preservePendingAnchor bool   // anchor legacy pending_review tasks with PendingSince==nil to their prior UpdatedAt (#12648)
	eventID               string // in-memory identity of an aborted continuation's own event
	afterCommit           func() // test synchronization after the brief commit and before ledger propagation; nil in production
}

// errScopeNothing: the change changes nothing (the same criteria and time, no words).
var errScopeNothing = errors.New("nothing to change")

// applyScope appends c to the log of to-do t's brief (reconstructed first when it has none) and applies the criteria
// and expected time it leaves to the ledger of every open to-do on that brief. The brief as it is then.
func (s *Service) applyScope(ctx context.Context, t Todo, c scopeChange) (briefs.TaskBrief, error) {
	if t.DoneAt != nil {
		return briefs.TaskBrief{}, fmt.Errorf("task %s is done already: its brief is closed; hand out a new task for what is left", t.ID)
	}
	// RunScope holds the book's transition lock from here to the propagation below, so an older writer cannot interleave
	// its ledger update. The to-do may have been closed or renamed while this change waited for the lock: read it again.
	open := func() (briefs.TaskBrief, error) {
		if cur, ok := s.todoNow(t.ID); ok {
			t = cur
		} else {
			return briefs.TaskBrief{}, fmt.Errorf("no task %q", t.ID)
		}
		if t.DoneAt != nil {
			return briefs.TaskBrief{}, fmt.Errorf("task %s is done already: its brief is closed; hand out a new task for what is left", t.ID)
		}
		brief, err := s.ensureTaskBrief(ctx, t)
		if err != nil {
			return briefs.TaskBrief{}, err
		}
		if brief.ID == "" {
			return briefs.TaskBrief{}, fmt.Errorf("task %s has no brief", t.ID)
		}
		return brief, nil
	}
	var (
		ev              briefs.BriefEvent
		skip            bool
		criteriaChanged bool
		contractChanged bool
		titleChanged    bool
		titleTo         string
	)
	prepare := func(current briefs.TaskBrief) (briefs.BriefEvent, bool, error) {
		floor := s.deliveryGate(ctx)
		if err := taskapp.ValidateDeliveryMode(floor, current.CompletionModeNow, c.CompletionMode); err != nil {
			return briefs.BriefEvent{}, false, err
		}
		contract := c.TaskContract.ChangesFrom(current)
		if c.WorkMode.Valid() && !current.WorkModeWasDeclared() {
			contract.WorkMode = c.WorkMode // a declaration also makes an already-effective default explicit
		}
		nextTitle, err := cleanScopeTitle(c.Title)
		if err != nil {
			return briefs.BriefEvent{}, false, err
		}
		titleFrom := ""
		titleTo = ""
		titleChanged = nextTitle != "" && nextTitle != t.Title
		if titleChanged {
			titleFrom, titleTo = t.Title, nextTitle
		}
		scopeAt := time.Now().UTC()
		if c.DecisionID != "" {
			if c.WorkMode != assistantwire.WorkModeExecute {
				return briefs.BriefEvent{}, false, errors.New("decision_id requires work_mode=execute")
			}
			pred, ok := s.todoPredecessor(ctx, t)
			grant, valid := s.continuationDecision(ctx, t, pred, c.DecisionID, scopeAt)
			if !ok || !pred.executionNeedsApproval() || !valid {
				return briefs.BriefEvent{}, false, handoffBlockerError{
					code: "permission_escalation",
					msg:  permconfirm.EscalationMessage(ctx, s.todoDB(), t.ID, c.DecisionID, pred.executionNeedsApproval(), pred.agent.LinkedAt, scopeAt),
				}
			}
			if c.executionSummary != nil {
				*c.executionSummary = permconfirm.ExecutionSummary(grant)
			}
			contract.WorkMode = c.WorkMode
		}
		next := current.Criteria
		if c.DoneWhen != nil {
			next = cleanDoneWhen(c.DoneWhen)
		}
		expect := max(0, min(c.Expect, 24*60))
		var added, dropped []string
		for _, x := range next {
			if !slices.Contains(current.Criteria, x) {
				added = append(added, x)
			}
		}
		for _, x := range current.Criteria {
			if !slices.Contains(next, x) {
				dropped = append(dropped, x)
			}
		}
		criteriaChanged = len(added)+len(dropped) > 0
		contractChanged = contract != (briefs.TaskContract{})
		if !criteriaChanged && !contractChanged && !titleChanged && (expect == 0 || expect == current.ExpectNow) && strings.TrimSpace(c.Change) == "" {
			skip = true
			return briefs.BriefEvent{}, false, nil
		}
		known := strings.Join(append(append([]string{current.Goal, t.Title, current.Handover}, current.DoneWhen...), current.Criteria...), "\n")
		if current.Request != nil {
			known += "\n" + current.Request.Text
		}
		known += s.ownerOnRecord(ctx, t)
		kind := briefs.EventScope
		var risk []string
		if expect > 0 && c.DoneWhen == nil && !contractChanged && !titleChanged {
			// Estimate explanations are audit data and never extend the authorized work.
			kind = briefs.EventEstimate
		} else {
			steps := addedDeliverySteps(floor, current.CompletionModeNow, contract.CompletionMode)
			riskText := c.Change + "\n" + strings.Join(added, "\n") + steps
			if titleChanged {
				riskText += "\n" + titleTo
			}
			risk = scopeRisk(riskText, known)
		}
		if words := risk; len(words) > 0 && c.Approval == nil {
			return briefs.BriefEvent{}, false, fmt.Errorf("this change adds a step only the owner may allow (%s: speaking for them to others, "+
				"spending their money or deleting what is theirs), and neither the brief, the owner's request nor their recorded "+
				"decisions and standing authorizations say it: it was not applied. %s", strings.Join(words, ", "), s.ownerStepRoute(ctx, c.By))
		}
		scopes := current.ScopeCount()
		scopeLimit := briefs.LogMax
		if s.autonomousOrchestration(ctx) {
			scopeLimit = briefs.LogMaxModelLed
		}
		if scopes >= scopeLimit {
			return briefs.BriefEvent{}, false, fmt.Errorf("task %s's scope changed %d times already: this is other work by now; close it (task_review) and hand out a new task", t.ID, scopes)
		}
		estimateSource := ""
		if expect > 0 && current.EstimateSourceNow != "" {
			estimateSource = briefs.EstimateOverride
		}
		evAt := scopeAt
		if kind == briefs.EventScope {
			if prev := current.ScopeRevision(); !evAt.After(prev) {
				evAt = prev.Add(time.Nanosecond)
			}
		}
		ev = briefs.BriefEvent{TaskContract: contract, At: evAt, Kind: kind, Todo: t.ID, By: c.By, Change: clip(oneLine(c.Change), 300),
			Why: clip(oneLine(c.Why), 300), TitleFrom: titleFrom, TitleTo: titleTo, Added: added, Dropped: dropped, ExpectMinutes: expect, EstimateSource: estimateSource}
		ev = ev.WithRollbackID(c.eventID)
		if c.DecisionID != "" {
			ev.DecisionID, ev.ScopeRevision = c.DecisionID, evAt
		}
		if criteriaChanged {
			ev.DoneWhen = next
			if ev.DoneWhen == nil {
				ev.DoneWhen = []string{}
			}
		}
		if len(risk) > 0 {
			ev.Approval = c.Approval
		}
		return ev, true, nil
	}

	step := func(briefNow briefs.TaskBrief, todoIDs []string) briefs.ScopeStepResult {
		if titleChanged {
			newTitle := titleTo
			if _, err := s.editTodoChecked(ctx, t.ID, db.TodoEdit{Title: &newTitle}, false, todoBlockerBindings{}, func(live Todo) error {
				if live.DoneAt != nil {
					return fmt.Errorf("task %s is done already: its brief is closed; hand out a new task for what is left", live.ID)
				}
				return nil
			}); err != nil {
				return briefs.NewScopeStepResult(true, fmt.Errorf("updating task title failed, scope change rolled back: %w", err))
			}
		}
		// Invalidate the previous review round and its stale Pass card (#28527).
		if taskapp.ScopeChangeReopensVerification(t.Supervision.state(t), criteriaChanged, contractChanged) {
			if err := s.reopenTodo(ctx, t.ID); err != nil {
				return briefs.NewScopeStepResult(false, fmt.Errorf("scope saved, but restarting personal verification failed: %w; retry task_scope", err))
			}
		}
		if c.afterCommit != nil {
			c.afterCommit()
		}
		for _, id := range todoIDs {
			o, ok := s.todoNow(id)
			if !ok || o.DoneAt != nil {
				continue
			}
			if ev.WorkMode != "" {
				s.restage(ctx, id, stages.Mark{})
			}
			if ev.CompletionMode != "" && o.Delivery != nil && o.Delivery.State == stages.DeliveryMerged {
				s.reconcileTaskDeployment(ctx, id)
			}
			// A task with no ledger gets none here: a ledger moves its notices into supervision messages (#4101).
			if o.Supervision == nil {
				continue
			}
			if _, _, err := s.updateSupervision(ctx, id, func(v *Supervision) bool {
				if c.preservePendingAnchor && v.State == reviewPending && v.PendingSince == nil && !v.UpdatedAt.IsZero() {
					// Anchor legacy pending_review ledgers before updateSupervision refreshes UpdatedAt so
					// a done_when-only exemption cannot reset the 10-minute #12648 settle clock.
					prior := v.UpdatedAt
					v.PendingSince = &prior
				}
				v.DoneWhen, v.ExpectMinutes = slices.Clone(briefNow.Criteria), briefNow.ExpectNow
				if criteriaChanged {
					v.recordAssignments(o.Agents, ev.At)
				}
				if (criteriaChanged || contractChanged) && (v.State == reviewAccepted || v.State == reviewCancelled) {
					// The terminal review covered the old scope (#6880).
					v.State = ""
					if v.Round > 0 {
						v.State = reviewRework
					}
				}
				return true
			}); err != nil {
				s.logf("task %s: scope: ledger: %v", id, err)
			}
		}
		s.todosChanged(ctx)
		return briefs.ScopeStepResult{}
	}

	v, _, err := s.tbriefs.RunScope(ctx, s, open, prepare, step)
	if err != nil {
		return briefs.TaskBrief{}, err
	}
	if skip {
		return v, errScopeNothing
	}
	return v, nil
}

// rescope is what agent_supervise and agent_send with a task do to a task of conversation self that exists already:
// self authors the scope change, an existing ledger keeps its supervisor (supervisor is the default for one without
// a ledger), and new criteria or a new expected time (none: kept) go through the brief's log as a scope change made
// through via. Its ledger as it is then.
func (s *Service) rescope(ctx context.Context, t Todo, self, supervisor, via string, doneWhen []string, expect int) (Supervision, error) {
	return s.rescopeWithEvent(ctx, t, self, supervisor, via, doneWhen, expect, "")
}

// rescopeWithEvent marks a continuation's scope event with an in-memory identity for its exact rollback.
func (s *Service) rescopeWithEvent(ctx context.Context, t Todo, self, supervisor, via string, doneWhen []string, expect int, eventID string) (Supervision, error) {
	if len(doneWhen) > 0 || expect > 0 {
		c := scopeChange{By: self, Why: "set through " + via, Expect: expect, eventID: eventID} // the tool is named in why, which is not read for risky words
		if len(doneWhen) > 0 {
			c.DoneWhen = doneWhen
			c.Change = "done_when replaced"
		}
		if o := s.callerOrigin(ctx, self); o.Request != nil && len(o.Request.Via) == 0 { // relayed words are no approval
			c.Approval = o.Request
		}
		if _, err := s.applyScope(ctx, t, c); err != nil && !errors.Is(err, errScopeNothing) {
			return Supervision{}, err
		}
	}
	// The dispatching conversation need not be its supervisor: a repeated side hand-off leaves main in charge (#5732).
	brief, briefed := s.tbriefs.OfTodo(s, t.ID)
	v, _, err := s.updateSupervision(ctx, t.ID, func(v *Supervision) bool {
		before := v.Supervisor
		if before == "" {
			v.Supervisor = supervisor
		}
		same := before == v.Supervisor
		if briefed && (!slices.Equal(v.DoneWhen, brief.Criteria) || v.ExpectMinutes != brief.ExpectNow) {
			v.DoneWhen, v.ExpectMinutes, same = slices.Clone(brief.Criteria), brief.ExpectNow, false
		}
		return !same
	})
	return v, err
}

// toolTaskScope is the assistant's task_scope: the supervisor of a task changes what it is to do or what done means,
// as an entry in its brief's log.
func (s *Service) toolTaskScope(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	var a struct {
		briefs.TaskContractInput
		TodoID        string    `json:"todo_id"`
		Title         *string   `json:"title"`
		Change        string    `json:"change"`
		Why           string    `json:"why"`
		DoneWhen      *[]string `json:"done_when"`
		ExpectMinutes int       `json:"expect_minutes"`
		InboxItem     string    `json:"inbox_item"`
		DecisionID    string    `json:"decision_id"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("arguments: %v", err)
	}
	contract, err := a.ValidatedContract()
	if err != nil {
		return "", err
	}
	nextTitle := ""
	if a.Title != nil {
		nextTitle, err = cleanScopeTitle(*a.Title)
		if err != nil {
			return "", err
		}
	}
	a.Change, a.Why = strings.TrimSpace(a.Change), strings.TrimSpace(a.Why)
	if a.Change == "" || a.Why == "" {
		return "", errors.New("task_scope needs change (what changes, in a sentence the owner can read) and why")
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return "", err
	}
	t, ok := s.todoNow(strings.TrimSpace(a.TodoID))
	if !ok {
		return "", fmt.Errorf("no task %q", a.TodoID)
	}
	if t.Origin == "" {
		return "", fmt.Errorf("%s is the user's own to-do, not a task that was handed out", t.ID)
	}
	supervisor := cmp.Or(supervisorOf(t), t.Origin)
	// Its supervisor only; the main conversation also for a task an earlier main conversation supervised (as task_review),
	// and the background supervisor for the tasks no leader supervises (supervise_background.go).
	if supervisor != self && !s.governsSpaceTask(ctx, self, t) && !(s.isMain(ctx, self) && !s.supervisionRoleOf(ctx, supervisor).IsLeader()) && !s.backgroundSupervises(ctx, self, t) {
		return "", fmt.Errorf("task %s is supervised by another conversation: only its supervisor changes its scope", t.ID)
	}
	// A card-less owner wait must not be pushed further out by an estimate extension or scope change (#12648); the
	// refusal happens before the brief is written. Only a done_when-only update on a task blocked by stale or pending
	// investigation findings is exempted, and estimate_due / expect_minutes remains strictly immutable.
	var nextDoneWhen []string
	if a.DoneWhen != nil {
		nextDoneWhen = cleanDoneWhen(*a.DoneWhen)
	}
	var currentCriteria []string
	if curBrief, ok := s.tbriefs.OfTodo(s, t.ID); ok {
		currentCriteria = curBrief.Criteria
	} else if t.Supervision != nil {
		currentCriteria = t.Supervision.DoneWhen
	}
	guardReq := taskScopeGuardRequest{
		hasDoneWhen:        a.DoneWhen != nil && len(nextDoneWhen) > 0,
		doneWhenChanged:    a.DoneWhen != nil && len(nextDoneWhen) > 0 && criteriaSetDiffers(currentCriteria, nextDoneWhen),
		changesEstimate:    a.ExpectMinutes != 0 || jsonHasKey(args, "expect_minutes") || jsonHasKey(args, "estimate_due"),
		changesOtherFields: a.WorkMode != nil || a.CompletionMode != nil || strings.TrimSpace(a.InboxItem) != "" || nextTitle != "",
	}
	findingsExempt, err := s.cardlessOwnerWaitGuard(ctx, t, guardReq)
	if err != nil {
		return "", err
	}
	source := PlanTask{InboxItem: a.InboxItem}
	if err := s.planExistingTaskInbox(ctx, machine, self, &source, t); err != nil {
		return "", err
	}
	var executionSummary string
	c := scopeChange{
		executionSummary:      &executionSummary,
		TaskContract:          contract,
		By:                    self,
		Change:                a.Change,
		Why:                   a.Why,
		Title:                 nextTitle,
		Expect:                a.ExpectMinutes,
		DecisionID:            strings.TrimSpace(a.DecisionID),
		preservePendingAnchor: findingsExempt,
	}
	if a.DoneWhen != nil {
		c.DoneWhen = nextDoneWhen
		if len(c.DoneWhen) == 0 {
			return "", errors.New("done_when: give the criteria as they are after the change (the whole list); a task is never left with none")
		}
	}
	if o := s.callerOrigin(ctx, self); o.Request != nil && len(o.Request.Via) == 0 { // relayed words are no approval
		c.Approval = o.Request
	}
	brief, err := s.applyScope(ctx, t, c)
	if errors.Is(err, errScopeNothing) {
		return "", errors.New("nothing changes: done_when and expect_minutes are as they were")
	}
	if err != nil {
		return "", err
	}
	if source.InboxItem != "" {
		var agents []SessionRef
		for _, a := range t.Agents {
			if a.ReleasedAt == nil && a.DismissedAt == nil {
				agents = append(agents, SessionRef{MachineID: a.MachineID, SessionID: a.SessionID})
			}
		}
		if err := s.linkExistingTaskInbox(ctx, self, source, t.ID, t.ID, agents); err != nil {
			return "", fmt.Errorf("scope updated on task %s, but its Inbox link was not saved: %w", t.ID, err)
		}
	}
	// On the findingsExempt path Expect is strictly 0, so applyScope leaves EstimateClockAt,
	// EstimateDueAt, EstimateDueToldAt, and ExpectNow untouched; skipping clearOverdue also
	// preserves any pending estimate_due/overdue signals instead of snoozing them.
	if !findingsExempt {
		s.clearOverdue(t.ID)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Logged on task %s's brief (the owner sees it in the next digest). Scope revision: %s. "+
		"Original brief goal: %q. Original criteria: %s. Effective criteria: %s. Dropped criteria: ",
		t.ID, brief.ScopeRevision().Format(time.RFC3339Nano), brief.Goal, criteriaWords(brief.DoneWhen, nil), criteriaWords(brief.Criteria, nil))
	dropped := brief.Dropped()
	for i, criterion := range dropped {
		if i > 0 {
			b.WriteString("; ")
		}
		fmt.Fprintf(&b, "%q", criterion.Criterion)
	}
	if len(dropped) == 0 {
		b.WriteString("none")
	}
	if findingsExempt {
		fmt.Fprintf(&b, ". expect_minutes %d (unchanged; estimate_due preserved while pending_review investigation findings are resolved).", brief.ExpectNow)
	} else {
		fmt.Fprintf(&b, ". expect_minutes %d; the clock restarts and runs to %s.", brief.ExpectNow,
			brief.DueAt.In(s.location(ctx)).Format("2006-01-02 15:04"))
	}
	if contract.WorkMode != "" {
		fmt.Fprintf(&b, " Effective work_mode is %s.", brief.WorkModeNow)
	}
	if s.autonomousOrchestration(ctx) {
		scopes := brief.ScopeCount()
		if scopes > briefs.LogMax {
			fmt.Fprintf(&b, " Note: this task has %d scope updates (hard limit %d); consider splitting into a new task if goals diverged.", scopes, briefs.LogMaxModelLed)
		}
	}
	if contract.CompletionMode != "" {
		fmt.Fprintf(&b, " Effective completion_mode is %s.", brief.CompletionModeNow)
	}
	if n := len(brief.Log); n > 0 {
		if last := brief.Log[n-1]; last.TitleFrom != "" && last.TitleTo != "" {
			fmt.Fprintf(&b, " Title updated: %q -> %q.", last.TitleFrom, last.TitleTo)
		}
	}
	b.WriteString(" To replace the agent against this scope, pass scope_revision to task_plan with continues. ")
	b.WriteString(cmp.Or(executionSummary, "To notify the same live agent, send the change with agent_send."))
	return b.String(), nil
}

// recordBriefCompletion keeps the first active completion of the current task_plan round. report_to_supervisor is
// normally earliest; recordBriefResult covers supervisor acceptance and judgeClose when no such report arrived.
func (s *Service) recordBriefCompletion(ctx context.Context, t Todo, source string, now time.Time) {
	if t.Supervision == nil || t.StartError != "" {
		return
	}
	brief, ok := s.tbriefs.OfTodo(s, t.ID)
	if !ok {
		return
	}
	if _, estimateSource, _ := brief.EstimateState(); estimateSource == "" {
		return // manual and pre-feature work has no automatic estimate history
	}
	if tip := s.briefTip(brief.ID); tip != "" && tip != t.ID {
		return // a late report from a superseded leg is not this brief's completion
	}
	roundID, start, ok := brief.RoundFor(t.ID, t.ReopenedAt)
	if !ok {
		return
	}
	var prevAt *time.Time
	if prev := brief.CompletionFor(roundID, t.ID); prev != nil {
		prevAt = &prev.At
	}
	now = cmp.Or(now, time.Now().UTC())
	var skip bool
	if roundID, start, skip = roundbind.BriefCompletionRoundLazy(roundID, start, prevAt, source, t.Supervision.ResumedAt, func() bool { _, u := unconfirmedStart(ctx, s, t.ID, "", false, false); return u }, now); skip || brief.CompletionFor(roundID, t.ID) != nil {
		return
	}
	actual := max(1, int((now.Sub(start)+time.Minute-1)/time.Minute)) // sub-minute work and an equal timestamp both remain a real, nonzero sample
	ev := briefs.BriefEvent{At: now.UTC(), Kind: briefs.EventCompletion, Todo: t.ID, Source: source, RoundID: roundID, ActualMinutes: actual}
	if _, changed, err := s.tbriefs.RecordCompletion(ctx, s, brief.ID, ev, roundID, t.ID); err != nil {
		s.logf("task %s: completion duration: %v", t.ID, err)
	} else if changed {
		s.clearEstimateDue(t.ID) // a queued deadline must not arrive after the active done report
		s.todosChanged(ctx)
		s.learnAcceptedEstimate(ctx, t.ID)
	}
}

// estimateDueKey names one automatic estimate revision: the brief and its dispatch / estimate-change timestamp.
func estimateDueKey(brief briefs.TaskBrief) string {
	if brief.EstimateClockAt.IsZero() {
		return ""
	}
	return brief.ID + "@" + brief.EstimateClockAt.UTC().Format(time.RFC3339Nano)
}

// estimateDueCurrent says whether key still names an eligible, unanswered explicit checkpoint deadline on t.
// Only explicit expect_minutes overrides (from task_plan or task_scope) wake supervisors on estimate_due; automatic
// (system_default / learned) estimates stay passive metadata for calibration and the fallback overdue clock (#21126).
func (s *Service) estimateDueCurrent(t Todo, brief briefs.TaskBrief, key string, queuedCopy bool) bool {
	if t.Supervision == nil || t.DoneAt != nil || brief.EstimateSourceNow != briefs.EstimateOverride || brief.EstimateDueAt.IsZero() ||
		brief.EstimateDueToldAt != nil && !queuedCopy || key == "" || key != estimateDueKey(brief) {
		return false
	}
	if tip := s.briefTip(brief.ID); tip != "" && tip != t.ID {
		return false
	}
	switch st := t.Supervision.state(t); st {
	case reviewPending, reviewNeedsUser, reviewParked, reviewTimedOut, reviewClosing:
		return false
	case "":
		if roundID, _, ok := brief.RoundFor(t.ID, t.ReopenedAt); ok && brief.CompletionFor(roundID, t.ID) != nil {
			return false // the done report already asked for review; the judge need not have run yet
		}
	}
	return true
}

// estimateDueSignal raises the one-shot review cue when the current estimate is due. Unlike overdue, no durable mark
// is written here: an untold cue is re-derived after a restart, then estimateDueTold marks accepted delivery.
func (s *Service) estimateDueSignal(ctx context.Context, t Todo, now time.Time) {
	if t.Supervision == nil || t.DoneAt != nil {
		return
	}
	if st := t.Supervision.state(t); st == reviewUserCheck {
		return // accepted by the supervisor and with the owner for their own check: no estimate review cue
	}
	brief, ok := s.tbriefs.OfTodo(s, t.ID)
	if !ok || now.Before(brief.EstimateDueAt) {
		return
	}
	if key := estimateDueKey(brief); s.estimateDueCurrent(t, brief, key, false) {
		s.signalAgain(ctx, superviseSignal{Todo: t.ID, Kind: sigEstimateDue, Key: key, At: now, Minutes: int(now.Sub(brief.EstimateClockAt).Minutes())}, now)
	}
}

// estimateDueTold persists accepted delivery for every supervisor route (conversation, direct leader, resumed leader).
func (s *Service) estimateDueTold(ctx context.Context, list []superviseSignal) {
	for _, g := range list {
		if g.Kind != sigEstimateDue {
			continue
		}
		brief, ok := s.tbriefs.OfTodo(s, g.Todo)
		if !ok || brief.EstimateSourceNow != briefs.EstimateOverride || g.Key != estimateDueKey(brief) {
			continue
		}
		if tip := s.briefTip(brief.ID); tip != "" && tip != g.Todo {
			continue
		}
		if brief.EstimateDueTold() != nil {
			continue
		}
		ev := briefs.BriefEvent{At: time.Now().UTC(), Kind: briefs.EventEstimateDue, Todo: g.Todo}
		changed, err := s.tbriefs.RecordEstimateDueTold(ctx, s, brief.ID, ev)
		if err != nil {
			s.logf("task %s: estimate due delivery: %v", g.Todo, err)
		}
		if changed {
			s.todosChanged(ctx)
		}
	}
}

// clearEstimateDue forgets a waiting review-due signal after completion, review or re-scope.
func (s *Service) clearEstimateDue(todoID string) {
	b := &s.supervise
	b.mu.Lock()
	b.init()
	delete(b.pending, todoID+"|"+sigEstimateDue)
	b.mu.Unlock()
}

// clearOverdue forgets waiting overdue and estimate_due signals after re-scope or closure.
func (s *Service) clearOverdue(todoID string) {
	b := &s.supervise
	b.mu.Lock()
	b.init()
	delete(b.pending, todoID+"|"+sigOverdue)
	s.forgetSupervisePending(todoID + "|" + sigOverdue)
	b.mu.Unlock()
	s.clearEstimateDue(todoID)
}

// briefClock raises estimate_due for explicit expect_minutes checkpoints and overdue at the older brief clock.
// Automatic (system_default / learned) estimates do not raise estimate_due (#21126). The first is marked only after
// accepted delivery; the second keeps its existing mark-before-signal behavior. Both run only on the brief tip.
func (s *Service) briefClock(ctx context.Context, t Todo, now time.Time) {
	s.estimateDueSignal(ctx, t, now)
	v := t.Supervision
	if v == nil || t.DoneAt != nil {
		return
	}
	if st := v.state(t); st == reviewNeedsUser || st == reviewPending || st == reviewParked || st == reviewTimedOut || st == reviewClosing || st == reviewUserCheck {
		return
	}
	brief, ok := s.tbriefs.OfTodo(s, t.ID)
	if !ok || brief.Overdue != nil || now.Before(brief.DueAt) {
		return
	}
	if s.briefTip(brief.ID) != t.ID {
		return // superseded: the to-do that took over carries the clock
	}
	clock := brief.ClockAt
	marked, err := s.tbriefs.MarkOverdue(ctx, s, brief.ID,
		briefs.BriefEvent{At: now.UTC(), Kind: briefs.EventOverdue, Todo: t.ID})
	if err != nil || !marked {
		if err != nil {
			s.logf("task %s: overdue: %v", t.ID, err)
		}
		return
	}
	s.todosChanged(ctx)
	s.signal(superviseSignal{Todo: t.ID, Kind: sigOverdue, Key: brief.ID + "@" + clock.UTC().Format(time.RFC3339),
		Minutes: int(now.Sub(clock).Minutes()), At: now})
}

// Task briefs (#3822, docs/assistant/unified-entry.md "Briefs"). The book, its locks, rules, writes, recovery and
// storage decoding live in assistant/task/briefs. This file keeps the root's request parsing, the Service-facing names
// as one-line delegations, and the cross-domain continuation/scope orchestration that still needs the to-do and
// supervision books.

// BriefStore is the brief package's database port, implemented by Service through todoDB.
func (s *Service) BriefStore() records.BriefStore {
	st, _ := s.todoDB().(records.BriefStore)
	return st
}

func (s *Service) BriefLogf(format string, args ...any) { s.logf(format, args...) }

func (s *Service) BriefChanged() { s.revision.Changed() }

// ---- reading ----

// briefTip is the to-do that carries brief id's work now: the one that joined it last (a take-over supersedes the
// to-dos before it, whether or not they were closed); "" when none is left.
func (s *Service) briefTip(id string) string {
	tip := ""
	for _, todo := range s.tbriefs.Todos(id) {
		if _, ok := s.todoNow(todo); ok {
			tip = todo
		}
	}
	return tip
}

// LineageStep is one to-do of a brief's lineage: who worked on it, from when to when, and why it stopped ("" while it
// goes on). Continues is the to-do it took the work over from.
type LineageStep struct {
	TodoID    string     `json:"todo_id"`
	Title     string     `json:"title,omitempty"`
	Agent     string     `json:"agent,omitempty"`
	Machine   string     `json:"machine,omitempty"`
	Session   string     `json:"session_id,omitempty"`
	Started   time.Time  `json:"started"`
	Ended     *time.Time `json:"ended,omitempty"`
	Why       string     `json:"why,omitempty"`
	Continues string     `json:"continues,omitempty"`
	// SupersededBy: the to-do that took its work over (Why is then the reason that one gave); it may still be open,
	// when the other was split off it.
	SupersededBy string `json:"superseded_by,omitempty"`
	Current      bool   `json:"current,omitempty"` // the to-do this lineage was asked for
}

// taskLineage is the chain of to-dos that carried to-do id's work (its brief's to-dos, oldest first).
func (s *Service) taskLineage(id string) []LineageStep {
	links := s.tbriefs.MembersOfTodo(id)
	return s.lineageOf(id, links, nil)
}

// briefLinks are the brief links read once for a whole list (GET /api/v1/todos).
type briefLinks struct {
	briefs.Index
	cold  map[string]Todo
	batch map[string]*briefs.Entry
}

func (s *Service) briefLinksWith(cold map[string]Todo) briefLinks {
	coldLinks := make([]briefs.ColdLink, 0, len(cold))
	for id, t := range cold {
		if h := t.historical; h != nil {
			coldLinks = append(coldLinks, briefs.NewColdLink(id, h.brief, briefs.LinkFromRow(h.link), h.head))
		}
	}
	return briefLinks{Index: s.tbriefs.BuildIndex(coldLinks), cold: cold}
}

// lineageOf is taskLineage(id) with links the to-dos on id's brief (nil or empty: it has none). It only reads links.
func (s *Service) lineageOf(id string, links map[string]briefs.TaskBriefLink, cold map[string]Todo) []LineageStep {
	return records.Lineage(id, links, briefs.SortTodos, func(l briefs.TaskBriefLink) (string, string) { return l.Continues, l.Reason },
		func(id string) (LineageStep, bool) { return s.lineageStep(id, cold) }, func(step *LineageStep, prev string, current bool, by, why string) {
			step.Continues, step.Current, step.SupersededBy = prev, current, by
			if why != "" {
				step.Why = why
			}
		})
}

// lineageStep is to-do id's own part of its step in a lineage: read where it is kept, without copying the whole to-do.
func (s *Service) lineageStep(id string, cold map[string]Todo) (LineageStep, bool) {
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	t := s.todos.todos[id]
	if t == nil {
		row, ok := cold[id]
		if !ok {
			return LineageStep{}, false
		}
		t = &row
	}
	step := LineageStep{TodoID: id, Title: t.Title, Started: t.CreatedAt}
	latest := records.LatestWorker(t.Agents, func(a TodoAgent) (string, time.Time) { return a.Source, a.LinkedAt })
	if latest != nil {
		step.Agent, step.Machine, step.Session = latest.Agent, latest.MachineID, latest.SessionID
	}
	if t.DoneAt != nil {
		at := *t.DoneAt
		step.Ended = &at
		step.Why = firstNonEmpty(t.StartError, t.CancelledReason, t.DoneReason)
	}
	return step, true
}

// withBrief is to-do t as the apps get it with its brief and lineage (GET /api/v1/todos/{id}).
func (s *Service) withBrief(t Todo) Todo {
	if v, ok := s.tbriefs.OfTodo(s, t.ID); ok {
		t.Brief = &v
		t = withoutRequestEcho(t, v)
		t.Lineage = s.taskLineage(t.ID)
	}
	return t
}

// withBriefFrom is withBrief for one to-do of a list, its lineage read from links (briefLinksWith).
func (s *Service) withBriefFrom(t Todo, links briefLinks) Todo {
	v, ok := s.tbriefs.From(s, t.ID, links.batch)
	if h := t.historical; !ok && h != nil && h.brief != nil {
		v, ok = h.brief.View(), true
	}
	if ok {
		t.Brief = &v
		t = withoutRequestEcho(t, v)
	}
	if ok || links.Of()[t.ID] != "" {
		t.Lineage = s.lineageOf(t.ID, links.On()[links.Of()[t.ID]], links.cold)
	}
	return t
}

// ---- making and linking ----

// continuationRollback identifies the exact event an aborted adoption owns and the review fields it may have reset.
type continuationRollback struct {
	brief           string
	eventID         string
	criteriaChanged bool
	before, after   map[string]*Supervision
	beforeEpoch     map[string]uint64
	afterEpoch      map[string]uint64
}

// continueBriefFor puts a newly adopted agent's card on its previous card's brief. Older tasks without one get a
// reconstructed brief first, so the source and take-over remain traceable in both directions (#5732). The rollback
// owns only its marked event and a terminal review state that event reset; concurrent events and reviews stay intact.
func (s *Service) continueBriefFor(ctx context.Context, self, supervisor string, previous, todo Todo, reason string, doneWhen []string, expect int) (Supervision, *continuationRollback, error) {
	brief, err := s.ensureTaskBrief(ctx, previous)
	if err != nil {
		return Supervision{}, nil, err
	}
	if brief.ID == "" {
		return Supervision{}, nil, fmt.Errorf("previous task %s has no brief", previous.ID)
	}
	snapshots := func() (map[string]*Supervision, map[string]uint64) {
		b := &s.supervise
		b.writeMu.Lock()
		defer b.writeMu.Unlock()
		out := map[string]*Supervision{}
		epochs := map[string]uint64{}
		for _, id := range s.tbriefs.Todos(brief.ID) {
			if t, ok := s.todoNow(id); ok && t.DoneAt == nil && t.Supervision != nil {
				out[id] = t.Supervision.clone()
				epochs[id] = b.roundEpochs[id]
			}
		}
		return out, epochs
	}
	before, beforeEpoch := snapshots()
	rollback := &continuationRollback{brief: brief.ID, eventID: randomHex(8), before: before, beforeEpoch: beforeEpoch}
	if err := s.tbriefs.Link(ctx, s, brief.ID, todo.ID, previous.ID, reason); err != nil {
		rollback.after, rollback.afterEpoch = rollback.before, rollback.beforeEpoch
		return Supervision{}, rollback, err
	}
	// Rescope also creates the new ledger when no criteria changed, inheriting the linked brief. Its error is fatal:
	// swallowing it would let a rejected risky takeover proceed with unapproved work (#5732).
	v, err := s.rescopeWithEvent(ctx, todo, self, supervisor, "agent_takeover", doneWhen, expect, rollback.eventID)
	rollback.after, rollback.afterEpoch = snapshots()
	if current, _, ok := s.tbriefs.Snapshot(s, brief.ID); ok {
		if found, changed := current.ContinuationEvent(rollback.eventID); found {
			rollback.criteriaChanged = changed
		}
	}
	return v, rollback, err
}

// continuationUnowned masks the fields applyScope itself can change. Comparing the rest across before, after and now
// tells rollback whether a concurrent review, report or other ledger write must be preserved.
func continuationUnowned(v *Supervision) *Supervision {
	if v == nil {
		return nil
	}
	out := v.clone()
	out.DoneWhen, out.Criteria, out.ExpectMinutes = nil, nil, 0
	out.State, out.PendingSince, out.UpdatedAt = "", nil, time.Time{}
	return out
}

// restoredLedger aligns criteria with the latest restored brief, never with an old snapshot. Review state and criterion
// evidence are restored only when the complete before/after/current evidence attributes those exact changes to this
// continuation and no different scope survives.
func (r *continuationRollback) restoredLedger(id string, current *Supervision, brief briefs.TaskBrief, epoch uint64) *Supervision {
	desired := current.clone()
	desired.DoneWhen, desired.ExpectMinutes = slices.Clone(brief.Criteria), brief.ExpectNow
	before, after := r.before[id], r.after[id]
	if before == nil || after == nil || r.beforeEpoch[id] != r.afterEpoch[id] || r.afterEpoch[id] != epoch ||
		!slices.Equal(before.DoneWhen, brief.Criteria) ||
		!reflect.DeepEqual(continuationUnowned(before), continuationUnowned(after)) ||
		!reflect.DeepEqual(continuationUnowned(after), continuationUnowned(current)) {
		return desired
	}
	expectedState := before.State
	if r.criteriaChanged && (before.State == reviewAccepted || before.State == reviewCancelled) {
		expectedState = ""
		if before.Round > 0 {
			expectedState = reviewRework
		}
	}
	if current.State == after.State && after.State == expectedState {
		desired.State = before.State
	}
	expectedCriteria := db.AlignTodoCriteria(after.DoneWhen, before.Criteria)
	if reflect.DeepEqual(current.Criteria, after.Criteria) && reflect.DeepEqual(after.Criteria, expectedCriteria) {
		desired.Criteria = before.clone().Criteria
	}
	return desired
}

// ensureTaskBrief is to-do t's brief, reconstructed now when it has none (a task from before briefs).
func (s *Service) ensureTaskBrief(ctx context.Context, t Todo) (briefs.TaskBrief, error) {
	if v, ok := s.tbriefs.CommittedOfTodo(s, t.ID); ok {
		return v, nil
	}
	if s.tbriefs.IsLinked(t.ID) {
		return briefs.TaskBrief{}, fmt.Errorf("cannot read linked brief for %q", t.ID)
	}
	// A closed predecessor can be a header from the agent index.
	s.todos.mu.RLock()
	cold := s.todos.history.Cold(t.ID)
	s.todos.mu.RUnlock()
	if cold {
		full, ok, err := s.todo(ctx, t.ID)
		if err != nil {
			return briefs.TaskBrief{}, err
		}
		if !ok {
			return briefs.TaskBrief{}, db.ErrTodoNotFound
		}
		t = full
	}
	rec := briefs.BriefRecord{CreatedAt: t.CreatedAt, StartedBy: briefs.ByUnknown, Conversation: t.Origin, Goal: t.Title,
		Reconstructed: true, Handover: clipMiddle(strings.TrimSpace(t.Notes), briefs.HandoverMax/2)}
	if t.Supervision != nil {
		rec.DoneWhen, rec.ExpectMinutes = t.Supervision.DoneWhen, t.Supervision.ExpectMinutes
	}
	if _, err := s.tbriefs.Create(ctx, s, rec, t.ID); err != nil {
		return briefs.TaskBrief{}, err
	}
	v, _ := s.tbriefs.CommittedOfTodo(s, t.ID) // the one it is on now: another call may have linked it first
	return v, nil
}

// backfillBriefs reconstructs the brief of every open task that has an agent and no brief (ensureTaskBrief), a few at
// a time.
func (s *Service) backfillBriefs(ctx context.Context, tasks []Todo) {
	n := 0
	for _, t := range tasks {
		if t.DoneAt != nil || len(t.Agents) == 0 || n >= 20 {
			continue
		}
		if _, ok := s.tbriefs.OfTodo(s, t.ID); ok {
			continue
		}
		if _, err := s.ensureTaskBrief(ctx, t); err != nil {
			s.logf("task %s: reconstruct its brief: %v", t.ID, err)
		}
		n++
	}
}

// knownOriginChannels returns the allowlist of external IM channels for brief origin extraction without invoking the
// channel list RPC for built-in Feishu, App UUID, or non-IM client message IDs.
func (s *Service) knownOriginChannels(ctx context.Context, clientMsgID string) []string {
	if !briefs.NeedsChannelLookup(clientMsgID) {
		return briefs.KnownOriginChannels(nil)
	}
	views, _ := s.channelsNow(ctx)
	return briefs.KnownOriginChannels(views)
}

// taskOriginChannel returns the private external IM channel and message ID recorded on an owner-asked task brief.
func (s *Service) taskOriginChannel(t Todo) (string, string) {
	if t.Thread != nil && t.Thread.ChatID != "" {
		return "", ""
	}
	b, ok := s.tbriefs.OfTodo(s, t.ID)
	if !ok {
		return "", ""
	}
	return briefs.OriginChannel(b)
}

// ---- who asked ----

// briefOrigin is who started the work conversation is handing out now, read off that conversation on machine.
// A tagged automatic continuation follows the input that originally started the work, which can be a wake.
// One the owner wrote is the request, verbatim. One Persona or another conversation put there (a supervision message,
// a notice, a follow-up, a routine's run, a relayed message) means the owner did not ask for this just now: the work is
// marked as started by the assistant, a leader or a routine, with what it followed, and no older message of the
// owner's is attributed. A conversation that cannot be read says unknown.
func (s *Service) briefOrigin(ctx context.Context, machine, conversation string) briefs.BriefRecord {
	rec := briefs.BriefRecord{StartedBy: briefs.ByUnknown, Conversation: conversation}
	if machine == "" || conversation == "" {
		return rec
	}
	var res proto.TurnOriginPage
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := s.call(cctx, machine, DeviceSessionItems, map[string]any{"session_id": conversation, "turns": briefs.OriginTurns, "lazy_images": true}, &res); err != nil {
		s.logf("brief: read %s on %s: %v", short(conversation), machine, err)
		return rec
	}
	it, source, words, ok := turnread.SelectBriefInputWithOrigin(res, channelpace.ClipContext)
	if !ok {
		return rec
	}
	if words != "" {
		rec.Request, rec.StartedBy = briefs.OwnerRequest(words, it.TS, conversation, it.ID, it.ClientMsgID, it.Text, s.knownOriginChannels(ctx, it.ClientMsgID)), briefs.ByOwner
		return rec
	}
	rec.StartedBy = briefs.ByAssistant
	if s.supervisionRoleOf(ctx, conversation).IsLeader() {
		rec.StartedBy = briefs.ByLeader
	}
	switch {
	case it.Wake:
		rec.Trigger = "wake"
	case source == nil:
		rec.Trigger, rec.TriggerTitle = "conversation", it.From
	case source.Kind == proto.SourcePatrol:
		rec.StartedBy, rec.Trigger, rec.TriggerTitle = briefs.ByRoutine, "routine", source.Title
	case source.Kind == proto.SourceFollowup:
		rec.Trigger, rec.TriggerTitle = "followup", source.Title
	case source.Kind == proto.SourceSupervision:
		rec.Trigger = "supervision"
	case source.Kind == proto.SourceConversation:
		rec.Trigger, rec.TriggerTitle = "conversation", source.Title
		if q := s.receivedQuote(ctx, it, source); q != nil {
			rec.Request = &q.BriefRequest
		}
	case source.Kind == proto.SourceMeeting:
		rec.Trigger, rec.TriggerTitle = "meeting", source.Title
	default:
		rec.Trigger, rec.TriggerTitle = "notice", source.Title
	}
	if it.Injected != nil && rec.TriggerTitle == "" {
		rec.TriggerTitle = it.Injected.Line
	}
	rec.TriggerTitle = clip(oneLine(rec.TriggerTitle), 120)
	return rec
}

// callerOrigin is briefOrigin for the conversation whose tool call this is (withToolCaller).
func (s *Service) callerOrigin(ctx context.Context, conversation string) briefs.BriefRecord {
	c, ok := ctx.Value(toolCallerKey{}).(toolCaller)
	if !ok || c.conversation != conversation {
		return briefs.BriefRecord{StartedBy: briefs.ByHub, Conversation: conversation}
	}
	if aside, ok := ctx.Value(asideCallerKey{}).(asideCallerRef); ok && aside.source == conversation {
		rec := s.briefOrigin(ctx, c.machine, aside.session)
		rec.Conversation = conversation
		return rec
	}
	return s.briefOrigin(ctx, c.machine, conversation)
}

// briefFor makes the brief of a task handed out outside a plan, with its origin, title and acceptance criteria.
func (s *Service) briefFor(ctx context.Context, origin briefs.BriefRecord, todo Todo, doneWhen []string, expect int) error {
	origin.Goal, origin.DoneWhen, origin.ExpectMinutes = todo.Title, doneWhen, expect
	_, err := s.tbriefs.Create(ctx, s, origin, todo.ID)
	if err != nil {
		s.logf("task %s: brief: %v", todo.ID, err)
	}
	return err
}

// ---- result against the brief (Service flow; the rule lives in task/briefs) ----

// BriefCriterion is the root-facing spelling of the owner's criterion row.
type BriefCriterion = briefs.BriefCriterion

// briefCriteriaFrom reads the supervision ledger facts from the to-do and asks the owner for the brief's criteria.
func briefCriteriaFrom(t Todo, brief briefs.TaskBrief) []briefs.BriefCriterion {
	var ledger []db.TodoCriterion
	if v := t.Supervision; v != nil {
		ledger = db.AlignTodoCriteria(v.DoneWhen, v.Criteria)
	}
	return briefs.CriteriaFrom(brief, ledger)
}

// briefCriteriaNow is each criterion of to-do t's brief as it stands while the work goes on, read from the
// supervision ledger; nil when there is no brief or it names no criterion.
func (s *Service) briefCriteriaNow(t Todo) []briefs.BriefCriterion {
	brief, ok := s.tbriefs.OfTodo(s, t.ID)
	if !ok {
		return nil
	}
	return briefCriteriaFrom(t, brief)
}

// recordBriefResult keeps how to-do t's work ended against its brief and answers it; nil when there is no brief or a
// later to-do carries the work on.
func (s *Service) recordBriefResult(ctx context.Context, t Todo, checks []ReviewCheck, alsoDone []string, by, verdict string) *briefs.BriefResult {
	brief, err := s.ensureTaskBrief(ctx, t)
	if err != nil || brief.ID == "" {
		if err != nil {
			s.logf("task %s: brief result: %v", t.ID, err)
		}
		return nil
	}
	if tip := s.briefTip(brief.ID); tip != "" && tip != t.ID {
		return nil
	}
	r := briefs.ResultOf(brief, checks, alsoDone, t.ID, by, verdict, time.Now())
	if _, _, err := s.tbriefs.SetResult(ctx, s, brief.ID, r); err != nil {
		s.logf("task %s: brief result: %v", t.ID, err)
		return nil
	}
	if verdict == reviewAccepted {
		source := briefCompletionReview
		if by == reviewerJudge {
			source = briefCompletionJudge
		}
		s.recordBriefCompletion(ctx, t, source, time.Now().UTC())
	}
	s.clearOverdue(t.ID)
	return &r
}

// resultOfTodo is how to-do id's work ended against its brief; nil while it has not, and for a to-do a later one took
// the work over from.
func (s *Service) resultOfTodo(id string) *briefs.BriefResult {
	brief, ok := s.tbriefs.OfTodo(s, id)
	if !ok || brief.Result == nil || brief.Result.Todo != id || len(brief.Result.Criteria) == 0 {
		return nil
	}
	return brief.Result
}
