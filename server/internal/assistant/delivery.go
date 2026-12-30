package assistant

import (
	"cmp"
	"context"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Delivery tracks the recorded release state separately from a task's stage. A delivery hold carries a display
// reason and an explicit actor. Forge observations, reviews and typed waits can supersede a recorded hold.

// deliveryClosable: a task delivered so far may be closed.
func deliveryClosable(state string) bool {
	return state == stages.DeliveryLive || state == stages.DeliveryNone
}

func (t Todo) hasStructuredDelivery(brief briefs.TaskBrief) bool {
	return t.hasTaskRuntime() || brief.WorkModeWasDeclared() || brief.CompletionModeNow.Valid()
}

// judgedDelivery validates the legacy done judge's JSON fields. Gate text is for display.
func judgedDelivery(state, gate, unblock string) stages.TodoDelivery {
	switch state = strings.ToLower(strings.TrimSpace(state)); state {
	case stages.DeliveryPR, stages.DeliveryMerged, stages.DeliveryOff:
		unblock = strings.ToLower(strings.TrimSpace(unblock))
		switch unblock {
		case stages.UnblockUser, stages.UnblockAgent, stages.UnblockOther:
		default:
			unblock = ""
		}
		return stages.TodoDelivery{State: state, Gate: clip(oneLine(gate), 40), Unblock: unblock}
	case stages.DeliveryLive, stages.DeliveryNone:
		return stages.TodoDelivery{State: state}
	default:
		return stages.TodoDelivery{}
	}
}

// stages.DeliveryStage is the stage bar's step a delivery shows at least (reports.go).
// displayStage projects progress for readers without advancing the task's recorded stage.
func (t Todo) displayStage(delivery *stages.TodoDelivery) string {
	if t.StageKind == "general" {
		return t.Stage
	}
	var prs taskview.PRProgress
	observe := func(p *stages.TodoPRStatus) {
		if p != nil && p.URL != "" {
			prs.Observe(p.State, p.Review, p.Checks, p.Draft, p.Conflicts)
		}
	}
	primary := t.PRStatus
	if t.PRURL != "" {
		primary = prFacts(t, t.PRURL)
	}
	observe(primary)
	for i := range t.OtherPRs {
		observe(&t.OtherPRs[i])
	}
	floor := ""
	if delivery != nil {
		floor = stages.DeliveryStage(delivery.State)
	}
	return prs.Stage(t.Stage, floor, t.PRURL != "" && primary == nil || len(t.PRs) > len(t.OtherPRs))
}

// setTaskDelivery keeps the delivery in the stage ledger and on the to-do.
// False leaves the previous state intact so deterministic supervision cannot consume a failed write.
func (s *Service) setTaskDelivery(ctx context.Context, id string, d stages.TodoDelivery) bool {
	return s.writeTaskDelivery(ctx, id, d, false)
}

func (s *Service) writeTaskDelivery(ctx context.Context, id string, d stages.TodoDelivery, legacy bool) bool {
	var reviewedAt time.Time // the latest review: a hold told to the supervisor before it is told again (#13191)
	if t, ok := s.todoNow(id); ok {
		if r := triageLatestReview(t.Supervision); r != nil {
			reviewedAt = r.At
		}
	}
	return s.stages().RecordDelivery(ctx, id, d, reviewedAt, legacy, func(st stages.TodoStage) {
		s.showOnTodo(id, func(t *Todo) { t.Delivery = st.Delivery })
		s.todosChanged(ctx)
	})
}

// Delivery gate tiers (assistant.delivery_gate): how far a PR/Issue-backed task must go before task_review accepted
// closes it. "merged" is the default; "live" matches legacy assistant.done_needs_delivery=true; "off" disables the
// gate (legacy assistant.done_needs_delivery=false).
const (
	deliveryGateOff    = taskapp.DeliveryGateOff
	deliveryGateMerged = taskapp.DeliveryGateMerged
	deliveryGateLive   = taskapp.DeliveryGateLive
)

// deliveryGate is the effective delivery closeout gate (off, merged or live; merged by default).
func (s *Service) deliveryGate(ctx context.Context) string {
	settings, _ := s.settingsLastGood(ctx)
	return settings.Delivery.Gate()
}

func (t Todo) observedDeploymentWait() bool {
	wait := t.WaitState
	if !t.runtimeObservedWait || wait == nil || wait.WaitingOn != assistantwire.WaitExternal || wait.Target.Kind != assistantwire.WaitTargetPR ||
		t.Delivery == nil || t.Delivery.State != stages.DeliveryMerged {
		return false
	}
	status, found := todoObservedPRState(t, wait.Target.Ref)
	return found && status.State == "merged" || !found && sameReplyPR(t.PRURL, wait.Target.Ref)
}

func (s *Service) reconcileDeploymentPolicy(ctx context.Context) {
	for id, stage := range s.stages().All(ctx) {
		if stage.Delivery == nil || stage.Delivery.State != stages.DeliveryMerged || stage.Deploy == nil && len(stage.Deployments) == 0 && !stage.ObservedWait {
			continue
		}
		task, ok := s.todoNow(id)
		if ok && task.DoneAt == nil && !task.Cancelled() {
			s.reconcileTaskDeployment(ctx, id)
		}
	}
}

func (s *Service) reconcileTaskDeployment(ctx context.Context, id string) {
	in, err := s.runtimeInputs(ctx, id)
	if err == nil {
		_, err = s.changeTaskRuntime(ctx, id, func(task *Todo, f stages.Follower) (bool, error) {
			return s.stages().GateChanged(ctx, id, in, func() bool { return task.observedDeploymentWait() }, f)
		})
	}
	if err != nil {
		s.logf("task %s: reconcile deployment policy: %v", id, err)
	}
}

// doneNeedsDelivery: a finished task closes only once live and checked (delivery_gate == live, or legacy
// assistant.done_needs_delivery == true; false by default).
func (s *Service) doneNeedsDelivery(ctx context.Context) bool {
	return s.deliveryGate(ctx) == deliveryGateLive
}

var deliveryLabels = map[string]string{stages.DeliveryPR: "停在 PR", stages.DeliveryMerged: "已合未上线", stages.DeliveryOff: "默认关待启用"}

var unblockLabels = map[string]string{stages.UnblockUser: "要用户点头", stages.UnblockAgent: "Agent 自己能接着做", stages.UnblockOther: "等别人 / CI / 环境",
	stages.UnblockSupervisor: "Agent 说要用户点头，督办还没判断，没给用户开卡"} // i18n-ignore: the snapshot's words

// currentDelivery reads the hold against the same facts for the apps and snapshot. The recorded delivery remains
// available to the deployment checks. Review, decision and forge writes already notify clients to read the todo again.
func currentDelivery(t Todo) *stages.TodoDelivery {
	if !t.Delivery.Held() {
		return t.Delivery
	}
	d := *t.Delivery
	structured := t.hasTaskRuntime()
	if p := prFacts(t, t.PRURL); !structured && d.State == stages.DeliveryPR && p != nil && !p.CheckedAt.IsZero() && !p.CheckedAt.Before(d.At) {
		if p.State == "merged" && len(polledPRs(t)) == 1 {
			d.State, d.Gate, d.Unblock = stages.DeliveryMerged, "", stages.UnblockAgent
		}
	}
	if t.DoneAt != nil {
		d.Gate, d.Unblock = "", ""
		return &d
	}
	d.SupervisorTold = time.Time{}
	if structured && !t.observedDeploymentWait() {
		if w := t.WaitState; t.Phase == assistantwire.TaskPhaseWaiting && d.Gate == "" && w != nil &&
			w.WaitingOn == assistantwire.WaitExternal && w.Target.Kind == assistantwire.WaitTargetPR && sameReplyPR(w.Target.Ref, t.PRURL) {
			d.Gate, d.Unblock = clip(oneLine(w.Reason), 60), stages.UnblockOther
		}
	}
	v := t.Supervision
	r := triageLatestReview(v)
	reviewed := false // the supervisor's own needs_user makes it the owner's
	if r != nil {
		switch {
		case v.parking() != nil && slices.Contains(parkWaitingOn, r.WaitingOn):
			d.Gate, d.Unblock = r.Reason, stages.UnblockOther
		case r.Verdict == reviewNeedsUser && triageReviewState(t) == reviewNeedsUser:
			d.Gate, d.Unblock = cmp.Or(r.Reason, r.Note), stages.UnblockUser
			reviewed = true
		case !r.At.Before(d.At) && (acceptanceStands(t) ||
			v.State == reviewUserCheck && userCheckAsked(t) && (t.ReopenedAt == nil || !r.At.Before(*t.ReopenedAt))):
			// The current round's personal verification replaces the earlier delivery approval.
			d.Gate, d.Unblock = "", ""
		case d.Unblock == stages.UnblockUser && !r.At.Before(d.At) &&
			(r.Verdict == reviewNeedsUser || r.Verdict == reviewParked || r.Verdict == reviewRework):
			// Rework or an ended wait supersedes the earlier owner gate until a new judgment supplies one.
			d.Gate, d.Unblock = "", stages.UnblockAgent
		}
	}
	if d.Unblock == stages.UnblockUser && !reviewed && supervisedHold(t, r) {
		d.Unblock = stages.UnblockSupervisor
	}
	return &d
}

// supervisedHold: task t has a supervisor and its latest review r (nil for none) came before its recorded delivery
// hold. Only the supervisor's needs_user card or a real interaction reaches the owner's Needs you; a hold an Agent or
// the done judge reported goes to the supervisor first, which opens the card, parks or sends the work on (#13191).
// An unsupervised task keeps its owner hold (#10787).
func supervisedHold(t Todo, r *TaskReview) bool {
	return t.Supervision != nil && t.Supervision.Supervisor != "" && t.Delivery != nil &&
		(r == nil || r.At.Before(t.Delivery.At))
}

// deliverySummary is an open task's held delivery in a line for the snapshot ("" when it is not held).
func deliverySummary(t Todo) string {
	d := currentDelivery(t)
	if t.DoneAt != nil || !d.Held() {
		return ""
	}
	out := deliveryLabels[d.State]
	if d.Gate != "" {
		out += "，卡在「" + d.Gate + "」"
	}
	if u := unblockLabels[d.Unblock]; u != "" {
		out += "，" + u
	}
	return out
}

// snapshotApprovals are the open tasks held for the user's nod, oldest first (scopeSnapshot shows a conversation the
// oldest snapshotApprovalLimit of its own).
func (s *Service) snapshotApprovals(ctx context.Context, web string) []prompts.SnapshotApproval {
	var list []Todo
	for _, t := range s.todosWhere(ctx, "*", func(t *Todo) bool { return t.DoneAt == nil }) {
		t.Delivery = currentDelivery(t)
		if t.Delivery.WaitsForOwner() {
			list = append(list, t)
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Delivery.At.Before(list[j].Delivery.At) })
	var out []prompts.SnapshotApproval
	for _, t := range list {
		gate := t.Delivery.Gate
		if gate == "" {
			gate = "等用户批准"
		}
		out = append(out, prompts.SnapshotApproval{ID: t.ID, Title: clip(oneLine(t.Title), 60), Stage: deliveryLabels[t.Delivery.State],
			Gate: clip(oneLine(gate), 60),
			Link: todoLink(web, t.ID), Owner: todoOwner(t)})
	}
	return out
}

// restage has the stages judge task id's kind again (stages.Book.Restage) with what mark says of it.
func (s *Service) restage(ctx context.Context, id string, mark stages.Mark) {
	t, ok := s.todoNow(id)
	if !ok {
		return
	}
	s.stages().Restage(ctx, id, mark, func() stages.KindEvidence {
		brief, hasBrief := s.tbriefs.CommittedOfTodo(s, id)
		criteria := brief.Criteria
		if !hasBrief && t.Supervision != nil {
			criteria = t.Supervision.DoneWhen
		}
		evidence := stages.NewKindEvidence(brief.WorkModeNow, firstNonEmpty(brief.Goal, t.Title), criteria)
		if st, ok := s.store().(todoRepositoryStore); ok && brief.WorkModeNow == assistantwire.WorkModeExecute {
			set, err := st.TodoRepositories(ctx, id)
			if err != nil {
				s.logf("task %s: repositories for stage kind: %v", id, err)
			}
			evidence = evidence.Repositories(err == nil && len(set.Repositories) > 0, err != nil)
		}
		return evidence
	}, func(st stages.TodoStage) {
		s.todos.mu.Lock()
		if t := s.todos.todos[id]; t != nil {
			t.StageKind = st.Kind
		}
		s.todos.mu.Unlock()
		s.todosChanged(ctx)
	})
}

// stageDone: task t's strip ends where it stands (stages.StripDone).
func stageDone(t Todo) bool {
	return stages.StripDone(t.DoneAt != nil && !t.Cancelled() && t.StartError == "", t.Stage, t.StageKind, t.PRURL, t.Delivery)
}
