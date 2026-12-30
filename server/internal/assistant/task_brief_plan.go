package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/dispatchmatch"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/gates"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func briefRequiredForPolicy(t *PlanTask, modelLed bool) (string, error) {
	return taskapp.CheckPlanBrief(t.Title, &t.Goal, &t.ContinuesWhy, t.Continues != "", t.DoneWhen, t.Readonly, modelLed)
}

func (s *Service) readonlyWriteApproval(ctx context.Context, id string) (time.Time, bool) {
	st, ok := s.store().(interface {
		ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error)
	})
	if !ok {
		return time.Time{}, false
	}
	rows, err := st.ListTodoDecisions(ctx, id, false)
	if err != nil {
		s.logf("task %s: read-only writable-scope approval: %v", id, err)
		return time.Time{}, false
	}
	readonlyAt := s.taskStage(ctx, id).ReadonlyAt
	if readonlyAt.IsZero() {
		if plans, err := s.planAssignmentCandidates(ctx, id); err == nil {
			for _, plan := range plans {
				for _, task := range plan.Tasks {
					if task.TodoID == id && task.Readonly && plan.UpdatedAt.After(readonlyAt) {
						readonlyAt = plan.UpdatedAt
					}
				}
			}
		}
	}
	if todo, ok := s.todoNow(id); ok && readonlyAt.IsZero() {
		readonlyAt = taskapp.ReadonlyAgentsFallback(len(todo.Agents), func(i int) (string, time.Time) { return todo.Agents[i].Source, todo.Agents[i].LinkedAt })
	}
	return taskapp.OwnerReadonlyApproval(rows, readonlyAt)
}

func (s *Service) openSuccessor(id string) (Todo, bool) {
	found, ok := gates.FindOpenSuccessor(id, func(cur string) []string {
		var out []string
		for pred, successors := range s.tbriefs.ContinuationMap() {
			if pred == cur {
				out = append(out, successors...)
			}
		}
		return out
	}, func(todo string) bool { t, ok := s.todoNow(todo); return ok && t.DoneAt == nil && !t.Cancelled() })
	if !ok {
		return Todo{}, false
	}
	return s.todoNow(found)
}

func errContinued(prev string, succ Todo) error { return gates.ErrContinued(prev, succ.ID, succ.Title) }

// takeOver binds a continuation to its original to-do, without stopping Agents or reopening it before Start.
// An unsafe or unauthorized handoff is refused, never replaced with a second to-do.
func (s *Service) takeOver(ctx context.Context, conversation string, t *PlanTask, planning bool) error {
	t.ReadonlyScopeChange, t.ReadonlyOwnerApproved = false, false
	id := cmp.Or(t.Continues, t.ReuseTodo)
	if id == "" {
		return nil
	}
	if t.Continues != "" && t.ReuseTodo != "" && t.ReuseTodo != t.Continues {
		return fmt.Errorf("continues and todo_id must name the same to-do")
	}
	if succ, ok := s.openSuccessor(t.Continues); ok {
		return errContinued(t.Continues, succ)
	}
	todo, err := s.taskTodoForConversation(ctx, conversation, id)
	if err != nil && t.Continues == "" && ownerStarts(ctx) && ctx.Value(ownerBackendTodoKey{}) == id {
		if manual, ok := s.todoNow(id); ok && manual.Origin == "" && supervisorOf(manual) == "" {
			todo, err = manual, nil
		}
	}
	if err != nil {
		return err
	}
	t.ReuseTodo = id
	if t.Readonly = taskapp.IsReadonlyTask(t.Readonly, t.Permission, t.Capability); t.Readonly {
		t.Capability = "readonly"
		return nil
	}
	readonly, roErr := todoHasReadonlyHistory(ctx, s, todo)
	if roErr != nil {
		return roErr
	}
	why := ""
	if t.Continues != "" {
		why = t.ContinuesWhy
		pred, _ := s.todoPredecessor(ctx, todo)
		grant, approved := s.continuationExecution(ctx, todo, pred)
		if t.ExecutionDecisionID != "" && (!approved || grant.ID != t.ExecutionDecisionID) {
			return permconfirm.ErrExecutionPermissionChanged
		}
		if approved && grant.ExecutionMode != "" {
			return s.bindExecutionGrant(ctx, t, grant)
		}
		if approved && why != "" && why != "continuation" && cmp.Or(t.Permission, "default") == "default" {
			t.ReadonlyOwnerApproved = true
			return nil
		}
	}
	if !readonly {
		return nil
	}
	if t.ReadonlyScopeChange, err = taskapp.CheckReadonlyReuse(id, why, t.CallerPermission, t.Capability); err == nil && t.ReadonlyScopeChange {
		t.ReadonlyOwnerApproved = ownerStarts(ctx)
		if !t.ReadonlyOwnerApproved {
			_, t.ReadonlyOwnerApproved = s.readonlyWriteApproval(ctx, id)
		}
		if t.ReadonlyOwnerApproved {
			t.ReadonlyScopeChange = false
		} else if !planning {
			t.ReadonlyOwnerApproved = s.freshReadonlyContinuation(ctx, taskapp.AuditedStartMachine(ctx), conversation, todo, t)
			if !t.ReadonlyOwnerApproved {
				s.observeReadonlyGuard(todo, conversation)
				return i18n.Err(dispatchmatch.ReadonlyScopeOwnerErrorKey(todo.ClosedForGood()), i18n.Args{"todo": id})
			}
		}
	} else if err != nil {
		s.observeReadonlyGuard(todo, conversation)
	}
	return err
}

func todoHasReadonlyHistory(ctx context.Context, s *Service, todo Todo) (bool, error) {
	st, stErr := s.readonlyReportStage(ctx, todo.ID)
	pred, hasPred := s.todoPredecessor(ctx, todo)
	isRO := func(p PlanTask) bool {
		return taskapp.IsReadonlyTask(p.Readonly, cmp.Or(p.StartPermission, p.Permission), p.Capability)
	}
	return dispatchcap.TodoHasReadonlyHistory(st.Readonly, st.ReadonlyOrigin, stErr, hasPred && pred.executionNeedsApproval(),
		len(todo.Agents), func(i int) bool {
			r, ok := s.resolvedLaunchFor(ctx, todo.Agents[i].MachineID, todo.Agents[i].SessionID)
			return ok && r.Todo == todo.ID && r.Capability == "readonly"
		}, todo.PlanID != "" || todo.Origin != "",
		func() (bool, error) {
			plan, at, err := s.currentPlanAssignment(ctx, todo)
			return err == nil && plan != nil && at >= 0 && at < len(plan.Tasks) && isRO(plan.Tasks[at]), err
		}, func(err error) bool { return errors.Is(err, errTaskNotInPlan) },
		func() (bool, error) {
			plans, err := s.planAssignmentCandidates(ctx, todo.ID)
			return slices.ContainsFunc(plans, func(pl *TaskPlan) bool {
				return slices.ContainsFunc(pl.Tasks, func(p PlanTask) bool { return p.TodoID == todo.ID && isRO(p) })
			}), err
		})
}

func (s *Service) observeReadonlyGuard(todo Todo, caller string) {
	if caller == cmp.Or(supervisorOf(todo), todo.DirectionID) {
		s.autopull.ObserveGuard(todo.ID, caller, false)
	}
}

func (s *Service) freshReadonlyContinuation(ctx context.Context, machine, conversation string, todo Todo, t *PlanTask) bool {
	pred, ok := s.todoPredecessor(ctx, todo)
	if !ok || machine == "" || t.Continues != todo.ID || t.Reroute != nil || t.Readonly {
		return false
	}
	_, stopped, listed, err := s.todoAgentStopPresenceRow(ctx, pred.agent)
	return taskapp.ReadonlyContinuationMode(listed && stopped && err == nil && !todobook.TodoHasActiveAgent(todo),
		pred.agent.MachineID == t.Machine, s.planSupervisorOrchestrates(ctx, machine, conversation, []PlanTask{*t}), s.trustedInternalCaller(ctx, machine, conversation))
}

// planBriefs gives each task of a plan from conversation (on machine) its brief as it will be kept, for the card to
// show before "Start": who asked is read off the conversation once (briefOrigin); a task that continues another takes
// that task's brief, with its criteria and expected time as they stand. The optional contracts from task_plan
// are in task order.
func (s *Service) planBriefs(ctx context.Context, machine, conversation string, tasks []PlanTask, contracts ...briefs.TaskContract) error {
	return s.planBriefsFromOrigin(ctx, machine, conversation, tasks, nil, contracts...)
}

func (s *Service) planBriefsFromOrigin(ctx context.Context, machine, conversation string, tasks []PlanTask, origin *briefs.BriefRecord, contracts ...briefs.TaskContract) error {
	for i := range tasks {
		t := &tasks[i]
		var contract briefs.TaskContract
		if i < len(contracts) {
			contract = contracts[i]
		}
		if t.Continues != "" {
			prev, ok, err := s.todo(ctx, t.Continues)
			if err != nil {
				return fmt.Errorf("task %d: continues: %w", i+1, err)
			}
			if !ok {
				return fmt.Errorf("task %d: continues: no task %q", i+1, t.Continues)
			}
			if prev.Origin == "" {
				return fmt.Errorf("task %d: continues: %s is the user's own to-do, not a task that was handed out", i+1, prev.ID)
			}
			brief, err := s.ensureTaskBrief(ctx, prev)
			if err != nil {
				return fmt.Errorf("task %d: continues: %v", i+1, err)
			}
			if t.ScopeRevision != "" && t.ScopeRevision != brief.ScopeRevision().Format(time.RFC3339Nano) {
				return fmt.Errorf("task %d: the scope of %s changed; read its brief and plan the continuation again", i+1, prev.ID)
			}
			if contract.ChangesFrom(brief) != (briefs.TaskContract{}) {
				return dispatchmatch.ContinuationContractError(i+1, prev.ID, true, prev.ClosedForGood())
			}
			// Its own prompt stays its own; what done means is the brief's, as its scope changes left it.
			// A continuation of an automatic brief keeps its current estimate. A manual or legacy brief becomes
			// automatic only now, through this task_plan dispatch, with the system default unless explicitly overridden.
			if t.EstimateSource == "" {
				if brief.EstimateSourceNow != "" {
					t.ExpectMinutes, t.EstimateSource = briefs.AutomaticEstimate(brief.ExpectNow, brief.EstimateSourceNow)
					t.EstimateEvidence = brief.EstimateEvidenceNow
				} else {
					t.ExpectMinutes, t.EstimateSource = briefs.AutomaticEstimate(0, "")
				}
			} else {
				t.ExpectMinutes, t.EstimateSource = briefs.AutomaticEstimate(t.ExpectMinutes, t.EstimateSource)
			}
			t.DoneWhen = brief.Criteria
			t.BoundaryConstraints = proto.MergeBoundaryConstraints(brief.BoundaryConstraints, t.BoundaryConstraints)
			t.Brief = &brief
			continue
		}
		if origin == nil {
			o := s.briefOrigin(ctx, machine, conversation)
			origin = &o
		}
		rec := *origin
		if current, ok := s.tbriefs.CommittedOfTodo(s, t.ReuseTodo); ok {
			if contract.ChangesFrom(current) != (briefs.TaskContract{}) {
				reused, _ := s.todoNow(t.ReuseTodo)
				return dispatchmatch.ContinuationContractError(i+1, t.ReuseTodo, false, reused.ClosedForGood())
			}
			rec.TaskContract = briefs.TaskContract{WorkMode: current.WorkModeNow, CompletionMode: current.CompletionModeNow, WorkModeDeclared: current.WorkModeWasDeclared()}
		} else {
			if err := taskapp.ValidateDeliveryMode(s.deliveryGate(ctx), "", contract.CompletionMode); err != nil {
				return fmt.Errorf("task %d: %w", i+1, err)
			}
			rec.TaskContract = contract.WithDefaultWorkMode(t.Readonly)
		}
		if t.EstimateCalibration {
			s.estimateNewPlanTask(ctx, conversation, t)
		} else {
			t.ExpectMinutes, t.EstimateSource = briefs.AutomaticEstimate(t.ExpectMinutes, t.EstimateSource)
		}
		rec.ID, rec.CreatedAt = "brief_"+randomHex(8), time.Now().UTC()
		rec.EstimateEvidence = t.EstimateEvidence
		rec.DistinctFrom = slices.Clone(t.DistinctFrom)
		rec.RepositoryDuplicateWarnings = slices.Clone(t.RepositoryDuplicateWarnings)
		rec.Goal, rec.DoneWhen, rec.ExpectMinutes, rec.EstimateSource, rec.OutOfBounds, rec.BoundaryConstraints = firstNonEmpty(t.Goal, t.Title), t.DoneWhen, t.ExpectMinutes, t.EstimateSource, t.OutOfBounds, t.BoundaryConstraints.Clone()
		if rec.StartedBy != briefs.ByOwner {
			rec.Reason = t.StartedWhy
		}
		v := briefs.ViewRecord(rec)
		t.Brief = &v
	}
	return nil
}

func (s *Service) checkContinuationScope(t *PlanTask) error {
	if t.Continues == "" {
		return nil
	}
	current, ok := s.tbriefs.OfTodo(s, t.Continues)
	var bID string
	var bRev time.Time
	if t.Brief != nil {
		bID, bRev = t.Brief.ID, t.Brief.ScopeRevision()
	}
	if err := gates.CheckContinuationScopeChange(ok, t.Brief != nil, current.ID, bID, current.ScopeRevision(), bRev, t.Continues); err != nil {
		return err
	}
	if ok && t.Brief != nil && !current.ClockAt.Equal(t.Brief.ClockAt) {
		t.ExpectMinutes, t.EstimateSource = briefs.AutomaticEstimate(current.ExpectNow, current.EstimateSourceNow)
		t.EstimateEvidence, t.Brief = current.EstimateEvidenceNow, &current
	}
	return nil
}

func continuationScopeChanged(todoID string) error { return gates.ErrContinuationScopeChanged(todoID) }

// briefStarted keeps the brief of plan p's task t and appends one dispatch round: the card's brief, dated from the
// start for new work, or the brief it continues. Every task_plan dispatch, including reuse of a manual/legacy to-do,
// gets an explicit round id and estimate source. A plan saved before briefs gets a reconstructed brief.
func (s *Service) briefStarted(ctx context.Context, p *TaskPlan, t *PlanTask, todo Todo) {
	startedAt := time.Now().UTC()
	t.ExpectMinutes, t.EstimateSource = briefs.AutomaticEstimate(t.ExpectMinutes, t.EstimateSource)
	briefID := ""
	if current, ok := s.tbriefs.OfTodo(s, todo.ID); ok {
		briefID = current.ID // a reused to-do keeps its brief and gains a new dispatch round below
	} else if t.Continues != "" {
		prev, ok, err := s.todo(ctx, t.Continues)
		if err == nil && ok {
			var brief briefs.TaskBrief
			brief, err = s.ensureTaskBrief(ctx, prev)
			if err == nil {
				err = s.tbriefs.Link(ctx, s, brief.ID, todo.ID, prev.ID, t.ContinuesWhy)
				briefID = brief.ID
			}
		}
		if err != nil {
			s.logf("task %s: brief of %s: %v", todo.ID, t.Continues, err)
			return
		}
		if briefID == "" {
			s.logf("task %s: the task it continues (%s) is gone: it gets a brief of its own", todo.ID, t.Continues)
		}
	}
	if briefID == "" {
		rec := briefs.BriefRecord{StartedBy: briefs.ByUnknown, Conversation: p.Conversation, Goal: firstNonEmpty(t.Goal, t.Title),
			DoneWhen: t.DoneWhen, ExpectMinutes: t.ExpectMinutes, EstimateSource: t.EstimateSource,
			EstimateEvidence: t.EstimateEvidence, OutOfBounds: t.OutOfBounds, BoundaryConstraints: t.BoundaryConstraints.Clone(), DistinctFrom: slices.Clone(t.DistinctFrom), RepositoryDuplicateWarnings: slices.Clone(t.RepositoryDuplicateWarnings)}
		if t.Brief != nil && !t.Brief.Reconstructed && t.Continues == "" {
			rec = t.Brief.BriefRecord
		}
		rec.CreatedAt = startedAt // the clock starts when the work is handed out, not when it was proposed
		v, err := s.tbriefs.Create(ctx, s, rec, todo.ID)
		if err != nil {
			s.logf("task %s: brief: %v", todo.ID, err)
			return
		}
		briefID = v.ID
	}
	roundID := p.ID + "/" + todo.ID + "@" + startedAt.Format(time.RFC3339Nano)
	dispatch := briefs.BriefEvent{At: startedAt, Kind: briefs.EventDispatch, Todo: todo.ID,
		Source: "task_plan", PlanID: p.ID, RoundID: roundID, ExpectMinutes: t.ExpectMinutes,
		EstimateSource: t.EstimateSource, EstimateEvidence: t.EstimateEvidence}
	_, changed, err := s.tbriefs.RecordDispatch(ctx, s, briefID, dispatch, roundID)
	if err != nil {
		s.logf("task %s: dispatch record: %v", todo.ID, err)
		return
	}
	if changed && t.EstimateCalibration {
		s.estimateDispatch(ctx, p, t, todo.ID, briefID, roundID, startedAt)
	}
}
